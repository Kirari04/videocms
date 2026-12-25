package tusupload

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"ch/kirari04/videocms/app"
	"ch/kirari04/videocms/auth"
	"ch/kirari04/videocms/background"
	"ch/kirari04/videocms/config"
	"ch/kirari04/videocms/logic"
	"ch/kirari04/videocms/models"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/tus/tusd/v2/pkg/filelocker"
	"github.com/tus/tusd/v2/pkg/filestore"
	tusd "github.com/tus/tusd/v2/pkg/handler"
	"gorm.io/gorm"
)

const BasePath = "/api/uploads/"

type contextKey string

const (
	userIDContextKey      contextKey = "videocms_tus_user_id"
	adminContextKey       contextKey = "videocms_tus_admin"
	apiKeyIDContextKey    contextKey = "videocms_tus_api_key_id"
	folderShareContextKey contextKey = "videocms_tus_folder_share"
)

type Service struct {
	Deps  *app.Deps
	Auth  *auth.Service
	Logic *logic.Service

	handler    http.Handler
	tusHandler *tusd.Handler
	storageDir string

	serverMu  sync.Mutex
	createMu  sync.Mutex
	cleanupMu sync.Mutex
	healthMu  sync.Mutex
	closeOnce sync.Once

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	health map[string]ConsumerHealth
}

type ConsumerHealth struct {
	Name        string
	Status      string
	Restarts    int
	LastStartAt *time.Time
	LastError   string
}

func NewService(deps *app.Deps, authSvc *auth.Service) *Service {
	if deps == nil {
		deps = &app.Deps{
			Snapshots: app.NewSnapshotStore(app.Snapshot{}),
		}
	}
	if deps.Snapshots == nil {
		deps.Snapshots = app.NewSnapshotStore(app.Snapshot{})
	}
	if authSvc == nil {
		authSvc = auth.NewService(deps)
	}
	logicSvc := logic.NewService(deps)

	ctx, cancel := context.WithCancel(context.Background())
	return &Service{
		Deps:   deps,
		Auth:   authSvc,
		Logic:  logicSvc,
		ctx:    ctx,
		cancel: cancel,
		health: make(map[string]ConsumerHealth),
	}
}

func (s *Service) Config() config.Config {
	if s != nil && s.Deps != nil && s.Deps.Snapshots != nil {
		return s.Deps.Config()
	}
	return config.Config{}
}

func (s *Service) db() *gorm.DB {
	if s != nil && s.Deps != nil && s.Deps.DB != nil {
		return s.Deps.DB
	}
	return nil
}

func activeStatuses() []string {
	return []string{
		models.UploadStatusCreated,
		models.UploadStatusUploading,
		models.UploadStatusUploaded,
		models.UploadStatusImporting,
		models.UploadStatusFailed,
	}
}

func (s *Service) ensureHandler() error {
	s.serverMu.Lock()
	defer s.serverMu.Unlock()

	if s.handler != nil {
		return nil
	}

	storageDir := filepath.Join(s.Config().FolderVideoUploadsPriv, "tus")
	if err := os.MkdirAll(storageDir, 0700); err != nil {
		return err
	}

	store := filestore.New(storageDir)
	locker := filelocker.New(storageDir)
	composer := tusd.NewStoreComposer()
	store.UseIn(composer)
	locker.UseIn(composer)

	handler, err := tusd.NewHandler(tusd.Config{
		BasePath:                BasePath,
		StoreComposer:           composer,
		MaxSize:                 0,
		DisableDownload:         true,
		Cors:                    &tusd.CorsConfig{Disable: true},
		NotifyCreatedUploads:    true,
		NotifyUploadProgress:    true,
		NotifyCompleteUploads:   true,
		NotifyTerminatedUploads: true,
		UploadProgressInterval:  time.Second,
		PreUploadCreateCallback: s.preUploadCreate,
	})
	if err != nil {
		return err
	}

	s.tusHandler = handler
	s.handler = http.StripPrefix(strings.TrimSuffix(BasePath, "/"), handler)
	s.storageDir = storageDir
	s.consumeEvents(handler)
	return nil
}

func (s *Service) EchoHandler(c echo.Context) error {
	if err := s.ensureHandler(); err != nil {
		c.Logger().Error(err)
		return c.NoContent(http.StatusInternalServerError)
	}

	s.ServeHTTP(c.Response(), c.Request())
	return nil
}

func (s *Service) StartCleanup(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}

	s.CleanupExpiredOnce()
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.CleanupExpiredOnce()
		}
	}
}

func (s *Service) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		s.cancel()
		s.wg.Wait()
	})
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := s.ensureHandler(); err != nil {
		log.Printf("[WARNING] failed to initialize tus upload server: %v\n", err)
		http.Error(w, "failed to initialize upload server", http.StatusInternalServerError)
		return
	}

	uploadID, valid := uploadIDFromPath(r.URL.Path)
	if !valid {
		http.Error(w, "invalid upload path", http.StatusBadRequest)
		return
	}
	var expiresAt *time.Time
	if r.Method != http.MethodOptions {
		ctx, status, message := s.authenticatedContext(r)
		if status != 0 {
			http.Error(w, message, status)
			return
		}
		r = r.WithContext(ctx)

		if uploadID != "" {
			session, status, message := s.authorizeUploadResource(ctx, uploadID)
			if status != 0 {
				http.Error(w, message, status)
				return
			}
			expiresAt = session.ExpiresAt
			if r.Method == http.MethodDelete && r.Header.Get("Tus-Resumable") == "1.0.0" {
				discarded, err := s.discardFinishedUpload(session)
				if err != nil {
					log.Printf("[WARNING] failed to discard tus upload %s: %v\n", uploadID, err)
					http.Error(w, "failed to remove upload", http.StatusInternalServerError)
					return
				}
				if discarded {
					w.Header().Set("Tus-Resumable", "1.0.0")
					w.WriteHeader(http.StatusNoContent)
					return
				}
			}
		}
	}

	rw := &expirationResponseWriter{
		ResponseWriter: w,
		request:        r,
		expiresAt:      expiresAt,
		service:        s,
	}
	s.handler.ServeHTTP(rw, r)
}

func (s *Service) authenticatedContext(r *http.Request) (context.Context, int, string) {
	if token := r.Header.Get(FolderShareHeader); token != "" {
		return s.sharedUploadContext(r, token)
	}
	bearer := auth.Authorization(r)
	if bearer == "" {
		return r.Context(), http.StatusForbidden, "No JWT Token"
	}
	parts := strings.Split(bearer, " ")
	tokenString := parts[len(parts)-1]

	if strings.HasPrefix(tokenString, "ak_") {
		db := s.db()
		if db == nil {
			return r.Context(), http.StatusInternalServerError, "database unavailable"
		}

		apiKey, err := s.Auth.VerifyApiKey(tokenString)
		if err != nil {
			return r.Context(), http.StatusForbidden, "Invalid or Expired API Key"
		}

		now := time.Now()
		db.Model(&models.ApiKey{}).Where("id = ?", apiKey.ID).Update("last_used_at", &now)
		db.Create(&models.ApiKeyAuditLog{
			ApiKeyID: apiKey.ID,
			UserID:   apiKey.UserID,
			Method:   r.Method,
			Path:     r.URL.Path,
			IP:       r.RemoteAddr,
		})

		ctx := context.WithValue(r.Context(), userIDContextKey, apiKey.UserID)
		ctx = context.WithValue(ctx, adminContextKey, false)
		ctx = context.WithValue(ctx, apiKeyIDContextKey, apiKey.ID)
		return ctx, 0, ""
	}

	token, claims, err := s.Auth.VerifyJWT(tokenString)
	if err != nil {
		return r.Context(), http.StatusForbidden, "Invalid JWT Token"
	}
	if !token.Valid {
		return r.Context(), http.StatusForbidden, "Expired JWT Token"
	}
	ctx := context.WithValue(r.Context(), userIDContextKey, claims.UserID)
	ctx = context.WithValue(ctx, adminContextKey, claims.Admin)
	return ctx, 0, ""
}

func userIDFromContext(ctx context.Context) (uint, bool) {
	userID, ok := ctx.Value(userIDContextKey).(uint)
	return userID, ok
}

func uploadIDFromPath(path string) (string, bool) {
	if path == BasePath || path == strings.TrimSuffix(BasePath, "/") {
		return "", true
	}
	id, ok := strings.CutPrefix(path, BasePath)
	parsed, err := uuid.Parse(id)
	return id, ok && err == nil && parsed.String() == id
}

func (s *Service) authorizeUploadResource(ctx context.Context, tusID string) (*models.UploadSession, int, string) {
	userID, ok := userIDFromContext(ctx)
	if !ok {
		return nil, http.StatusForbidden, "No JWT Token"
	}

	db := s.db()
	if db == nil {
		return nil, http.StatusInternalServerError, "database unavailable"
	}

	var session models.UploadSession
	err := db.Where("tus_id = ?", tusID).First(&session).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, http.StatusNotFound, "upload not found"
	}
	if err != nil {
		log.Printf("[WARNING] failed to authorize tus upload %s: %v\n", tusID, err)
		return nil, http.StatusInternalServerError, "failed to authorize upload"
	}
	if session.UserID != userID {
		return nil, http.StatusForbidden, "upload belongs to another user"
	}
	if status, err := s.authorizeSharedSession(ctx, &session); err != nil {
		return nil, status, err.Error()
	}
	if isExpired(&session) {
		s.expireSession(&session)
		return nil, http.StatusGone, "upload expired"
	}
	return &session, 0, ""
}

func (s *Service) preUploadCreate(hook tusd.HookEvent) (tusd.HTTPResponse, tusd.FileInfoChanges, error) {
	s.createMu.Lock()
	defer s.createMu.Unlock()

	db := s.db()
	if db == nil {
		return tusd.HTTPResponse{}, tusd.FileInfoChanges{}, tusd.NewError("ERR_DATABASE", "database unavailable", http.StatusInternalServerError)
	}

	userID, ok := userIDFromContext(hook.Context)
	if !ok {
		return tusd.HTTPResponse{}, tusd.FileInfoChanges{}, tusd.NewError("ERR_AUTH_REQUIRED", "authentication required", http.StatusForbidden)
	}

	cfg := s.Config()
	if cfg.UploadEnabled == nil || !*cfg.UploadEnabled {
		return tusd.HTTPResponse{}, tusd.FileInfoChanges{}, tusd.NewError("ERR_UPLOAD_DISABLED", "uploads are disabled", http.StatusForbidden)
	}

	info := hook.Upload
	if info.Size <= 0 {
		return tusd.HTTPResponse{}, tusd.FileInfoChanges{}, tusd.NewError("ERR_INVALID_UPLOAD_LENGTH", "upload size must be greater than zero", http.StatusBadRequest)
	}
	if cfg.MaxUploadFilesize > 0 && info.Size > cfg.MaxUploadFilesize {
		return tusd.HTTPResponse{}, tusd.FileInfoChanges{}, tusd.NewError("ERR_MAX_SIZE_EXCEEDED", "maximum upload size exceeded", http.StatusRequestEntityTooLarge)
	}

	name := strings.TrimSpace(info.MetaData["filename"])
	if name == "" {
		name = strings.TrimSpace(info.MetaData["name"])
	}
	if name == "" || len(name) > 128 {
		return tusd.HTTPResponse{}, tusd.FileInfoChanges{}, tusd.NewError("ERR_INVALID_METADATA", "filename is required and must be at most 128 characters", http.StatusBadRequest)
	}

	parentFolderID, err := parseOptionalUint(info.MetaData["parent_folder_id"])
	if err != nil {
		return tusd.HTTPResponse{}, tusd.FileInfoChanges{}, tusd.NewError("ERR_INVALID_METADATA", "parent_folder_id must be a positive integer", http.StatusBadRequest)
	}
	if status, err := logic.ValidateFolderDestination(db, parentFolderID, userID); err != nil {
		return tusd.HTTPResponse{}, tusd.FileInfoChanges{}, tusd.NewError("ERR_INVALID_PARENT", err.Error(), status)
	}
	share, _ := hook.Context.Value(folderShareContextKey).(*models.FolderShare)
	if share != nil {
		if status, err := s.validateSharedDestination(share, parentFolderID); err != nil {
			return tusd.HTTPResponse{}, tusd.FileInfoChanges{}, tusd.NewError("ERR_SHARE_DESTINATION", err.Error(), status)
		}
		if !validSharedFilename(name) {
			return tusd.HTTPResponse{}, tusd.FileInfoChanges{}, tusd.NewError("ERR_INVALID_METADATA", "video extension is not supported", http.StatusBadRequest)
		}
	}

	clientUploadUUID := strings.TrimSpace(info.MetaData["client_upload_uuid"])
	if clientUploadUUID == "" {
		clientUploadUUID = uuid.NewString()
	}
	if _, err := uuid.Parse(clientUploadUUID); err != nil {
		return tusd.HTTPResponse{}, tusd.FileInfoChanges{}, tusd.NewError("ERR_INVALID_METADATA", "client_upload_uuid must be a UUID", http.StatusBadRequest)
	}
	if status, err := s.validateUploadGroup(hook.Context, userID, clientUploadUUID, parentFolderID, name); err != nil {
		return tusd.HTTPResponse{}, tusd.FileInfoChanges{}, tusd.NewError("ERR_UPLOAD_GROUP", err.Error(), status)
	}

	kind := models.UploadKindSingle
	if info.IsPartial {
		kind = models.UploadKindPartial
	}
	if info.IsFinal {
		kind = models.UploadKindFinal
	}

	if status, err := s.enforceMaxUploadFileSize(userID, clientUploadUUID, kind, info.Size); err != nil {
		return tusd.HTTPResponse{}, tusd.FileInfoChanges{}, tusd.NewError("ERR_MAX_SIZE_EXCEEDED", err.Error(), status)
	}

	quotaBytes := info.Size
	if kind == models.UploadKindFinal {
		quotaBytes = 0
	}
	tusID := uuid.NewString()
	expiresAt := time.Now().Add(models.UploadRetention)
	session := models.UploadSession{
		UUID:             uuid.NewString(),
		ClientUploadUUID: clientUploadUUID,
		TusID:            tusID,
		Protocol:         models.UploadProtocolTus,
		Kind:             kind,
		Status:           models.UploadStatusCreated,
		Name:             name,
		Size:             info.Size,
		Offset:           0,
		QuotaBytes:       quotaBytes,
		PartCount:        len(info.PartialUploads),
		ParentFolderID:   parentFolderID,
		UserID:           userID,
		ExpiresAt:        &expiresAt,
	}
	if share != nil {
		session.FolderShareID = share.ID
		session.FolderShareVersion = share.AccessVersion
	}

	createStatus := http.StatusBadRequest
	if err := db.Transaction(func(tx *gorm.DB) error {
		if status, err := logic.CheckUploadSessionLimit(tx, userID, clientUploadUUID, cfg.MaxUploadSessions); err != nil {
			createStatus = status
			return err
		}
		if status, err := logic.CheckStorageQuotaTx(tx, userID, quotaBytes, ""); err != nil {
			createStatus = status
			return err
		}
		if status, err := logic.ValidateFolderDestination(tx, parentFolderID, userID); err != nil {
			createStatus = status
			return err
		}
		if share != nil {
			if status, err := s.validateSharedCreate(tx, share, &session, info.MetaData); err != nil {
				createStatus = status
				return err
			}
		}
		if err := tx.Create(&session).Error; err != nil {
			return err
		}
		if kind != models.UploadKindFinal {
			return nil
		}

		var partials []models.UploadSession
		if err := tx.Where("tus_id IN ?", info.PartialUploads).Find(&partials).Error; err != nil {
			return err
		}
		if len(partials) != len(info.PartialUploads) {
			return fmt.Errorf("one or more partial uploads were not found")
		}

		byTusID := map[string]models.UploadSession{}
		for _, partial := range partials {
			if partial.UserID != userID || partial.ClientUploadUUID != clientUploadUUID || partial.FolderShareID != session.FolderShareID || partial.FolderShareVersion != session.FolderShareVersion || (share != nil && (partial.ParentFolderID != parentFolderID || partial.Name != name)) {
				return fmt.Errorf("partial upload belongs to another user or upload group")
			}
			if partial.Kind != models.UploadKindPartial {
				return fmt.Errorf("upload %s is not a partial upload", partial.TusID)
			}
			byTusID[partial.TusID] = partial
		}

		for index, partialTusID := range info.PartialUploads {
			partial := byTusID[partialTusID]
			if err := tx.Create(&models.UploadPart{
				UploadSessionID:        session.ID,
				PartialUploadSessionID: partial.ID,
				Index:                  index,
				TusID:                  partialTusID,
			}).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return tusd.HTTPResponse{}, tusd.FileInfoChanges{}, tusd.NewError("ERR_UPLOAD_REJECTED", err.Error(), createStatus)
	}

	metadata := tusd.MetaData{}
	for key, value := range info.MetaData {
		metadata[key] = value
	}
	metadata["filename"] = name
	metadata["parent_folder_id"] = strconv.FormatUint(uint64(parentFolderID), 10)
	metadata["client_upload_uuid"] = clientUploadUUID

	return tusd.HTTPResponse{
			Header: tusd.HTTPHeader{
				"Upload-Expires": expiresAt.UTC().Format(http.TimeFormat),
			},
		},
		tusd.FileInfoChanges{
			ID:       tusID,
			MetaData: metadata,
		},
		nil
}

func (s *Service) enforceMaxUploadFileSize(userID uint, clientUploadUUID string, kind string, uploadSize int64) (int, error) {
	cfg := s.Config()
	if cfg.MaxUploadFilesize <= 0 || kind != models.UploadKindPartial {
		return http.StatusOK, nil
	}

	var currentGroupSize int64
	if err := s.db().Model(&models.UploadSession{}).
		Where("user_id = ?", userID).
		Where("client_upload_uuid = ?", clientUploadUUID).
		Where("kind = ?", models.UploadKindPartial).
		Where("status IN ?", activeStatuses()).
		Select("COALESCE(SUM(size), 0)").
		Scan(&currentGroupSize).Error; err != nil {
		return http.StatusInternalServerError, fmt.Errorf("failed to validate upload size")
	}

	if currentGroupSize+uploadSize > cfg.MaxUploadFilesize {
		return http.StatusRequestEntityTooLarge, fmt.Errorf("maximum upload size exceeded")
	}
	return http.StatusOK, nil
}

func parseOptionalUint(value string) (uint, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, nil
	}
	parsed, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0, err
	}
	return uint(parsed), nil
}

func (s *Service) consumeEvents(handler *tusd.Handler) {
	s.consumeHookEvents("tus-created-events", handler.CreatedUploads, func(event tusd.HookEvent) {
		s.updateSessionFromEvent(event)
	})
	s.consumeHookEvents("tus-progress-events", handler.UploadProgress, func(event tusd.HookEvent) {
		s.updateSessionFromEvent(event)
	})
	s.consumeHookEvents("tus-complete-events", handler.CompleteUploads, func(event tusd.HookEvent) {
		s.completeSessionFromEvent(event)
	})
	s.consumeHookEvents("tus-terminated-events", handler.TerminatedUploads, func(event tusd.HookEvent) {
		s.terminateSession(event.Upload.ID)
	})
}

func (s *Service) consumeHookEvents(name string, events <-chan tusd.HookEvent, consume func(tusd.HookEvent)) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		now := time.Now()
		s.setConsumerHealth(ConsumerHealth{Name: name, Status: "running", LastStartAt: &now})
		for {
			select {
			case <-s.ctx.Done():
				s.setConsumerStatus(name, "stopped", "")
				return
			case event, ok := <-events:
				if !ok || s.ctx.Err() != nil {
					s.setConsumerStatus(name, "stopped", "event channel closed")
					return
				}
				if panicMessage := consumeSafely(consume, event); panicMessage != "" {
					s.healthMu.Lock()
					health := s.health[name]
					health.Status = "degraded"
					health.Restarts++
					health.LastError = panicMessage
					s.health[name] = health
					s.healthMu.Unlock()
					continue
				}
				s.setConsumerStatus(name, "running", "")
			}
		}
	}()
}

func consumeSafely(consume func(tusd.HookEvent), event tusd.HookEvent) (panicMessage string) {
	defer func() {
		if recovered := recover(); recovered != nil {
			panicMessage = fmt.Sprintf("panic: %v", recovered)
		}
	}()
	consume(event)
	return ""
}

func (s *Service) setConsumerHealth(health ConsumerHealth) {
	s.healthMu.Lock()
	s.health[health.Name] = health
	s.healthMu.Unlock()
}

func (s *Service) setConsumerStatus(name, status, lastError string) {
	s.healthMu.Lock()
	health := s.health[name]
	health.Name, health.Status, health.LastError = name, status, lastError
	s.health[name] = health
	s.healthMu.Unlock()
}

func (s *Service) ConsumerHealth() []ConsumerHealth {
	if s == nil {
		return nil
	}
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	result := make([]ConsumerHealth, 0, len(s.health))
	for _, health := range s.health {
		result = append(result, health)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

// receivingStatuses are the only states tus events may change. Events are
// delivered asynchronously, so they can arrive after an upload has completed
// or while it is being imported.
func receivingStatuses() []string {
	return []string{models.UploadStatusCreated, models.UploadStatusUploading}
}

func isReceiving(status string) bool {
	return slices.Contains(receivingStatuses(), status)
}

func (s *Service) updateSessionFromEvent(event tusd.HookEvent) {
	if err := s.recordReceived(event.Upload, false); err != nil {
		log.Printf("[WARNING] failed to record progress of tus upload %s: %v\n", event.Upload.ID, err)
	}
}

func (s *Service) completeSessionFromEvent(event tusd.HookEvent) {
	if err := s.recordReceived(event.Upload, true); err != nil {
		log.Printf("[WARNING] failed to record completion of tus upload %s: %v\n", event.Upload.ID, err)
	}
}

// recordReceived moves a session forward to the reported offset. The status and
// offset never move backwards, so late or reordered events are harmless and
// every received byte is logged once.
func (s *Service) recordReceived(info tusd.FileInfo, complete bool) error {
	db := s.db()
	if db == nil {
		return errors.New("database unavailable")
	}
	return db.Transaction(func(tx *gorm.DB) error {
		var session models.UploadSession
		if err := tx.Where("tus_id = ? AND status IN ?", info.ID, receivingStatuses()).First(&session).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			return err
		}

		updates := map[string]interface{}{}
		if path := info.Storage[filestore.StorageKeyPath]; path != "" {
			updates["storage_path"] = path
		}
		if path := info.Storage[filestore.StorageKeyInfoPath]; path != "" {
			updates["info_path"] = path
		}
		received := info.Offset - session.Offset
		if received > 0 {
			updates["offset"] = info.Offset
		}
		if complete {
			updates["status"] = models.UploadStatusUploaded
			updates["completed_at"] = time.Now()
		} else if info.Offset > 0 {
			updates["status"] = models.UploadStatusUploading
		}
		if len(updates) == 0 {
			return nil
		}

		if err := tx.Model(&session).Updates(updates).Error; err != nil {
			return err
		}
		if received <= 0 || session.Kind == models.UploadKindFinal {
			return nil
		}
		return tx.Create(&models.UploadLog{
			UserID:          session.UserID,
			UploadSessionID: session.ID,
			Bytes:           uint64(received),
		}).Error
	})
}

// completeReceived marks a session as uploaded once all of its bytes are on
// disk. The client can finalize before the completion event is consumed, and
// that event is lost when the server stops, so the stored file is authoritative.
func (s *Service) completeReceived(session *models.UploadSession) error {
	if !isReceiving(session.Status) {
		return nil
	}
	stat, err := os.Stat(s.uploadDataPath(session))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if stat.Size() != session.Size {
		return nil
	}
	if err := s.recordReceived(tusd.FileInfo{ID: session.TusID, Offset: session.Size}, true); err != nil {
		return err
	}
	return s.db().Unscoped().First(session, session.ID).Error
}

// uploadDataPath falls back to the location tusd uses by default, because the
// stored path is only known after the creation event has been consumed.
func (s *Service) uploadDataPath(session *models.UploadSession) string {
	if session.StoragePath != "" || session.TusID == "" {
		return session.StoragePath
	}
	return filepath.Join(s.Config().FolderVideoUploadsPriv, "tus", session.TusID)
}

func (s *Service) uploadInfoPath(session *models.UploadSession) string {
	if session.InfoPath != "" || session.TusID == "" {
		return session.InfoPath
	}
	return filepath.Join(s.Config().FolderVideoUploadsPriv, "tus", session.TusID+".info")
}

func (s *Service) terminateSession(tusID string) {
	db := s.db()
	if db == nil {
		return
	}

	now := time.Now()
	var session models.UploadSession
	if err := db.Where("tus_id = ?", tusID).First(&session).Error; err != nil {
		return
	}
	db.Model(&session).Updates(map[string]interface{}{
		"status":     models.UploadStatusCanceled,
		"expires_at": &now,
	})
	db.Delete(&session)
}

func isExpired(session *models.UploadSession) bool {
	if session.ExpiresAt == nil {
		return false
	}
	if session.Status == models.UploadStatusDone || session.Status == models.UploadStatusCanceled || session.Status == models.UploadStatusExpired {
		return false
	}
	return time.Now().After(*session.ExpiresAt)
}

func (s *Service) expireSession(session *models.UploadSession) error {
	_, err := s.removeSession(session.ID, models.UploadStatusExpired, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("status IN ? AND expires_at IS NOT NULL AND expires_at < ?", activeStatuses(), time.Now())
	})
	return err
}

// discardFinishedUpload removes an upload that no longer receives data. An
// import attempt moves the file out of tusd's storage, so tusd itself can only
// answer 404 and the upload would keep its quota and session slot until expiry.
func (s *Service) discardFinishedUpload(session *models.UploadSession) (bool, error) {
	return s.removeSession(session.ID, models.UploadStatusCanceled, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("status IN ?", []string{models.UploadStatusUploaded, models.UploadStatusFailed})
	})
}

// removeSession deletes a session and its files if it still matches the given
// condition. Claiming it in the same transaction keeps an import that starts
// concurrently from losing its file; a failed removal is rolled back and can be
// retried.
func (s *Service) removeSession(id uint, status string, condition func(*gorm.DB) *gorm.DB) (bool, error) {
	removed := false
	err := s.db().Transaction(func(tx *gorm.DB) error {
		now := time.Now()
		claim := condition(tx.Model(&models.UploadSession{}).Where("id = ?", id)).Updates(map[string]interface{}{
			"status":     status,
			"expires_at": &now,
		})
		if claim.Error != nil {
			return fmt.Errorf("mark upload %s: %w", status, claim.Error)
		}
		if claim.RowsAffected == 0 {
			return nil
		}
		var session models.UploadSession
		if err := tx.First(&session, id).Error; err != nil {
			return fmt.Errorf("load upload: %w", err)
		}
		var cleanupErr error
		if path := s.uploadDataPath(&session); path != "" {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove upload data: %w", err))
			}
		}
		if path := s.uploadInfoPath(&session); path != "" {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove upload metadata: %w", err))
			}
		}
		if cleanupErr != nil {
			return cleanupErr
		}
		if err := tx.Delete(&session).Error; err != nil {
			return fmt.Errorf("delete upload: %w", err)
		}
		removed = true
		return nil
	})
	return removed && err == nil, err
}

func (s *Service) CleanupExpiredOnce() {
	if err := s.CleanupExpiredOnceE(); err != nil {
		log.Printf("[WARNING] failed to clean expired tus uploads: %v\n", err)
	}
}

// CleanupExpiredOnceE performs one cleanup pass and returns every material
// failure so a durable maintenance task can classify, retry, and expose it.
func (s *Service) CleanupExpiredOnceE() error {
	s.cleanupMu.Lock()
	defer s.cleanupMu.Unlock()

	db := s.db()
	if db == nil {
		return errors.New("database unavailable")
	}

	// Simple uploads used to be stored without an expiry, so failed ones and those
	// interrupted before they were queued held their quota and slot forever.
	now := time.Now()
	if err := db.Model(&models.UploadSession{}).
		Where("protocol = ? AND expires_at IS NULL AND updated_at < ?", models.UploadProtocolSimple, now.Add(-models.UploadRetention)).
		Where("status = ? OR (status = ? AND (background_job_id IS NULL OR background_job_id = ''))", models.UploadStatusFailed, models.UploadStatusUploaded).
		UpdateColumn("expires_at", now.Add(-time.Second)).Error; err != nil {
		return fmt.Errorf("expire abandoned simple uploads: %w", err)
	}

	var sessions []models.UploadSession
	if err := db.Where("expires_at IS NOT NULL AND expires_at < ? AND status IN ?", time.Now(), activeStatuses()).Find(&sessions).Error; err != nil {
		return fmt.Errorf("find expired uploads: %w", err)
	}
	var cleanupErr error
	for i := range sessions {
		if err := s.expireSession(&sessions[i]); err != nil {
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("upload %s: %w", sessions[i].TusID, err))
		}
	}
	cleanupErr = errors.Join(cleanupErr, s.cleanupLegacyUploadSessions())
	return cleanupErr
}

func (s *Service) ListSessions(userID uint) ([]models.UploadSessionsGetResponse, error) {
	db := s.db()
	if db == nil {
		return nil, errors.New("database unavailable")
	}

	var sessions []models.UploadSessionsGetResponse
	err := db.
		Model(&models.UploadSession{}).
		Where("user_id = ?", userID).
		Where("status IN ?", activeStatuses()).
		Where("kind <> ?", models.UploadKindPartial).
		Order("created_at DESC").
		Find(&sessions).Error
	return sessions, err
}

func (s *Service) Finalize(uploadID string, userID uint) (int, *models.Link, error) {
	return s.FinalizeContext(context.Background(), uploadID, userID)
}

func (s *Service) FinalizeContext(ctx context.Context, uploadID string, userID uint) (int, *models.Link, error) {
	return s.finalizeContext(ctx, uploadID, userID, false)
}

// ResumeFinalizeContext is reserved for the durable task handler. Unlike a
// direct finalize request, it may resume a session left in the importing state
// after process interruption.
func (s *Service) ResumeFinalizeContext(ctx context.Context, uploadID string, userID uint) (int, *models.Link, error) {
	return s.finalizeContext(ctx, uploadID, userID, true)
}

func (s *Service) finalizeContext(ctx context.Context, uploadID string, userID uint, allowResume bool) (int, *models.Link, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	db := s.db()
	if db == nil {
		return http.StatusInternalServerError, nil, errors.New("database unavailable")
	}

	var session models.UploadSession
	if err := db.Unscoped().Where("tus_id = ?", uploadID).First(&session).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return http.StatusNotFound, nil, fmt.Errorf("upload not found")
		}
		return http.StatusInternalServerError, nil, echo.ErrInternalServerError
	}

	if session.UserID != userID {
		return http.StatusForbidden, nil, echo.ErrForbidden
	}
	if session.Kind == models.UploadKindPartial {
		return http.StatusBadRequest, nil, fmt.Errorf("partial uploads cannot be finalized")
	}
	if session.LinkID > 0 {
		var link models.Link
		if err := db.First(&link, session.LinkID).Error; err != nil {
			return http.StatusInternalServerError, nil, echo.ErrInternalServerError
		}
		return http.StatusOK, &link, nil
	}

	// The file ID and staging path are deterministic so a worker restart can
	// resume finalization after either the filesystem move or the database
	// transaction has completed.
	fileUUID := uuid.NewSHA1(uuid.NameSpaceURL, []byte(fmt.Sprintf("videocms:upload:%d:%d:%s", userID, session.ID, session.ClientUploadUUID))).String()
	if link, err := s.findFinalizedUpload(fileUUID, userID); err != nil {
		return http.StatusInternalServerError, nil, echo.ErrInternalServerError
	} else if link != nil {
		if err := s.completeFinalize(&session, link); err != nil {
			return http.StatusInternalServerError, nil, echo.ErrInternalServerError
		}
		return http.StatusOK, link, nil
	}
	if isExpired(&session) {
		s.expireSession(&session)
		return http.StatusGone, nil, fmt.Errorf("upload expired")
	}

	cfg := s.Config()
	storagePath := s.uploadDataPath(&session)
	extension := strings.ToLower(filepath.Ext(session.Name))
	destinationPath := filepath.Join(cfg.FolderVideoUploadsPriv, "import-"+fileUUID+extension)
	if _, err := os.Stat(destinationPath); err == nil {
		storagePath = destinationPath
	}

	stat, err := os.Stat(storagePath)
	if err != nil {
		s.failFinalize(&session, fmt.Sprintf("uploaded file not found: %v", err))
		return http.StatusNotFound, nil, fmt.Errorf("uploaded file not found")
	}
	if stat.Size() != session.Size {
		if isReceiving(session.Status) {
			// The client is still sending data. Failing the session here would
			// stop its progress from being recorded.
			return http.StatusConflict, nil, errors.New("upload is not complete")
		}
		s.failFinalize(&session, fmt.Sprintf("uploaded file size mismatch: server %d, expected %d", stat.Size(), session.Size))
		return http.StatusConflict, nil, fmt.Errorf("uploaded file size mismatch: server %d, expected %d", stat.Size(), session.Size)
	}

	if session.Status != models.UploadStatusUploaded && session.Status != models.UploadStatusFailed {
		if session.Status == models.UploadStatusImporting {
			if allowResume {
				// A previous attempt already acquired the session. The durable task
				// owns retries, so continuing here is safe and makes the move resumable.
				goto importFile
			}
			return http.StatusConflict, nil, fmt.Errorf("upload is already importing")
		}
		if err := s.completeReceived(&session); err != nil {
			return http.StatusInternalServerError, nil, echo.ErrInternalServerError
		}
	}

	if err := s.transitionToImporting(&session); err != nil {
		return http.StatusConflict, nil, err
	}

importFile:
	if storagePath != destinationPath {
		if err := os.Rename(storagePath, destinationPath); err != nil {
			s.failFinalize(&session, fmt.Sprintf("failed to move uploaded file: %v", err))
			return http.StatusInternalServerError, nil, echo.ErrInternalServerError
		}
		storagePath = destinationPath
	}
	if err := db.Unscoped().Model(&models.UploadSession{}).Where("id = ?", session.ID).Update("storage_path", destinationPath).Error; err != nil {
		return http.StatusInternalServerError, nil, echo.ErrInternalServerError
	}

	if !background.BeginCommit(ctx, "Importing uploaded video") {
		// Nothing was imported, so release the session. Otherwise a canceled
		// import could be neither resumed directly nor removed.
		if err := db.Model(&models.UploadSession{}).
			Where("id = ? AND status = ?", session.ID, models.UploadStatusImporting).
			Update("status", models.UploadStatusUploaded).Error; err != nil {
			log.Printf("[WARNING] failed to release canceled import of upload %s: %v\n", session.TusID, err)
		}
		return http.StatusConflict, nil, context.Canceled
	}
	status, link, cloned, err := s.Logic.CreateFileContext(ctx, &destinationPath, session.ParentFolderID, session.Name, fileUUID, session.Size, userID, session.ClientUploadUUID)
	if err != nil {
		s.failFinalize(&session, err.Error())
		return status, nil, err
	}
	if cloned {
		_ = os.Remove(destinationPath)
	}

	if err := s.completeFinalize(&session, link); err != nil {
		return http.StatusInternalServerError, nil, echo.ErrInternalServerError
	}
	return http.StatusOK, link, nil
}

func (s *Service) findFinalizedUpload(fileUUID string, userID uint) (*models.Link, error) {
	var file models.File
	if err := s.db().Where("uuid = ?", fileUUID).First(&file).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	var link models.Link
	if err := s.db().Where("file_id = ? AND user_id = ?", file.ID, userID).Order("id ASC").First(&link).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &link, nil
}

func (s *Service) completeFinalize(session *models.UploadSession, link *models.Link) error {
	now := time.Now()
	if err := s.db().Transaction(func(tx *gorm.DB) error {
		group := tx.Model(&models.UploadSession{}).Unscoped().Select("id").Where("client_upload_uuid = ? AND user_id = ?", session.ClientUploadUUID, session.UserID)
		if err := tx.Model(&models.UploadLog{}).Where("upload_session_id IN (?)", group).Update("file_id", link.FileID).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.UploadSession{}).Unscoped().Where("client_upload_uuid = ? AND user_id = ?", session.ClientUploadUUID, session.UserID).Updates(map[string]interface{}{
			"status": models.UploadStatusDone, "file_id": link.FileID, "link_id": link.ID,
			"finalized_at": &now, "error": "",
		}).Error; err != nil {
			return err
		}
		return tx.Where("client_upload_uuid = ? AND user_id = ?", session.ClientUploadUUID, session.UserID).Delete(&models.UploadSession{}).Error
	}); err != nil {
		log.Printf("[WARNING] failed to update finalized upload session: %v\n", err)
		return err
	}
	s.removeTusFilesForGroup(session.ClientUploadUUID, session.UserID)
	return nil
}

func (s *Service) EnqueueFinalize(ctx context.Context, uploadID string, userID uint) (*background.Job, bool, int, error) {
	db := s.db()
	if db == nil || s.Deps.Background == nil {
		return nil, false, http.StatusServiceUnavailable, errors.New("background service unavailable")
	}
	var session models.UploadSession
	if err := db.Unscoped().Where("tus_id = ?", uploadID).First(&session).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, false, http.StatusNotFound, errors.New("upload not found")
		}
		return nil, false, http.StatusInternalServerError, errors.New("failed to load upload")
	}
	if session.UserID != userID {
		return nil, false, http.StatusForbidden, errors.New("upload not found")
	}
	if status, err := s.authorizeSharedSession(ctx, &session); err != nil {
		return nil, false, status, err
	}
	if session.Kind == models.UploadKindPartial {
		return nil, false, http.StatusBadRequest, errors.New("partial uploads cannot be finalized")
	}
	if isExpired(&session) {
		s.expireSession(&session)
		return nil, false, http.StatusGone, errors.New("upload expired")
	}
	if err := s.completeReceived(&session); err != nil {
		return nil, false, http.StatusInternalServerError, errors.New("failed to inspect upload")
	}
	if session.Status != models.UploadStatusUploaded && session.Status != models.UploadStatusFailed && session.Status != models.UploadStatusImporting && session.Status != models.UploadStatusDone {
		return nil, false, http.StatusConflict, errors.New("upload is not complete")
	}
	if share, _ := ctx.Value(folderShareContextKey).(*models.FolderShare); share != nil && session.BackgroundJobID == "" {
		if status, err := s.validateSharedCapacity(db, share, session.Size, session.ClientUploadUUID); err != nil {
			return nil, false, status, err
		}
	}
	if session.BackgroundJobID == "" {
		// The upload arrived in time. Keep cleanup away while it waits for a worker.
		if err := db.Model(&models.UploadSession{}).
			Where("client_upload_uuid = ? AND user_id = ? AND status IN ?", session.ClientUploadUUID, userID, activeStatuses()).
			Update("expires_at", time.Now().Add(models.UploadRetention)).Error; err != nil {
			return nil, false, http.StatusInternalServerError, errors.New("failed to update upload")
		}
	}
	ownerID := session.UserID
	job, reused, err := s.Deps.Background.Enqueue(ctx, background.JobSpec{
		Kind: "media.ingest", Visibility: background.VisibilityUser, OwnerID: &ownerID,
		SubjectType: "upload_session", SubjectID: session.TusID,
		IdempotencyKey: fmt.Sprintf("upload:%d:%s", userID, session.ClientUploadUUID), Label: "Import " + session.Name,
		Tasks: []background.TaskSpec{{
			Kind: "media.import", Queue: background.QueueStorage, Phase: "Importing upload",
			Payload: map[string]any{"uploadSessionId": session.ID}, DedupeKey: fmt.Sprintf("upload:%d", session.ID),
			Priority: 40, Required: true, Weight: 20,
		}},
	})
	if err != nil {
		return nil, false, http.StatusInternalServerError, err
	}
	if err := db.Unscoped().Model(&models.UploadSession{}).
		Where("client_upload_uuid = ? AND user_id = ?", session.ClientUploadUUID, userID).
		Update("background_job_id", job.ID).Error; err != nil {
		return nil, false, http.StatusInternalServerError, err
	}
	return job, reused, http.StatusAccepted, nil
}

func (s *Service) transitionToImporting(session *models.UploadSession) error {
	if session.Status == models.UploadStatusImporting {
		return fmt.Errorf("upload is already importing")
	}
	if session.Status != models.UploadStatusUploaded && session.Status != models.UploadStatusFailed {
		return fmt.Errorf("upload is not complete")
	}

	res := s.db().Model(&models.UploadSession{}).
		Where("id = ? AND status IN ?", session.ID, []string{models.UploadStatusUploaded, models.UploadStatusFailed}).
		Updates(map[string]interface{}{
			"status":     models.UploadStatusImporting,
			"expires_at": time.Now().Add(models.UploadRetention),
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return fmt.Errorf("upload is already importing")
	}
	session.Status = models.UploadStatusImporting
	return nil
}

func (s *Service) failFinalize(session *models.UploadSession, message string) {
	s.db().Model(session).Updates(map[string]interface{}{
		"status": models.UploadStatusFailed,
		"error":  message,
	})
}

func (s *Service) removeTusFilesForGroup(clientUploadUUID string, userID uint) {
	var sessions []models.UploadSession
	if err := s.db().Unscoped().
		Where("client_upload_uuid = ? AND user_id = ?", clientUploadUUID, userID).
		Find(&sessions).Error; err != nil {
		return
	}
	for _, session := range sessions {
		if path := s.uploadDataPath(&session); path != "" {
			_ = os.Remove(path)
		}
		if path := s.uploadInfoPath(&session); path != "" {
			_ = os.Remove(path)
		}
	}
}

func (s *Service) cleanupLegacyUploadSessions() error {
	type legacyUploadSession struct {
		ID            uint
		SessionFolder string
	}

	db := s.db()
	var hasSessionFolder int
	if err := db.Raw("SELECT COUNT(*) FROM pragma_table_info('upload_sessions') WHERE name = 'session_folder'").Scan(&hasSessionFolder).Error; err != nil {
		return fmt.Errorf("inspect legacy upload schema: %w", err)
	}
	if hasSessionFolder == 0 {
		return nil
	}

	var sessions []legacyUploadSession
	err := db.Raw(`
		SELECT id, session_folder
		FROM upload_sessions
		WHERE (tus_id IS NULL OR tus_id = '')
		  AND (protocol IS NULL OR protocol = '')
		  AND deleted_at IS NULL
	`).Scan(&sessions).Error
	if err != nil {
		return fmt.Errorf("find legacy upload sessions: %w", err)
	}
	var cleanupErr error
	for _, session := range sessions {
		if session.SessionFolder != "" {
			if err := os.RemoveAll(session.SessionFolder); err != nil {
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove legacy upload %d: %w", session.ID, err))
				continue
			}
		}
		now := time.Now()
		if err := db.Model(&models.UploadSession{}).Where("id = ?", session.ID).Updates(map[string]interface{}{
			"status":     models.UploadStatusExpired,
			"expires_at": &now,
		}).Error; err != nil {
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("mark legacy upload %d expired: %w", session.ID, err))
			continue
		}
		if err := db.Delete(&models.UploadSession{}, session.ID).Error; err != nil {
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("delete legacy upload %d: %w", session.ID, err))
		}
	}
	return cleanupErr
}

type expirationResponseWriter struct {
	http.ResponseWriter
	request   *http.Request
	expiresAt *time.Time
	service   *Service
	wrote     bool
}

var _ interface {
	http.ResponseWriter
	Unwrap() http.ResponseWriter
} = (*expirationResponseWriter)(nil)

func (w *expirationResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *expirationResponseWriter) WriteHeader(statusCode int) {
	if w.wrote {
		return
	}
	w.wrote = true

	cfg := config.Config{}
	if w.service != nil {
		cfg = w.service.Config()
	}

	header := w.Header()
	if ext := header.Get("Tus-Extension"); ext != "" && !strings.Contains(ext, "expiration") {
		header.Set("Tus-Extension", ext+",expiration")
	}
	if cfg.MaxUploadFilesize > 0 && header.Get("Tus-Max-Size") == "" {
		header.Set("Tus-Max-Size", strconv.FormatInt(cfg.MaxUploadFilesize, 10))
	}
	if w.expiresAt != nil && statusCode < http.StatusBadRequest {
		header.Set("Upload-Expires", w.expiresAt.UTC().Format(http.TimeFormat))
	}
	if location := header.Get("Location"); location != "" {
		header.Set("Location", rewriteTusUploadURLWithBaseURL(w.request, location, cfg.BaseUrl))
	}
	if concat := header.Get("Upload-Concat"); concat != "" {
		header.Set("Upload-Concat", rewriteTusUploadConcatHeaderWithBaseURL(w.request, concat, cfg.BaseUrl))
	}
	w.ResponseWriter.WriteHeader(statusCode)
}

func (w *expirationResponseWriter) Write(data []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}
