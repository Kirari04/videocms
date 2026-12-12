package logic

import (
	"ch/kirari04/videocms/helpers"
	"ch/kirari04/videocms/models"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"

	"gorm.io/gorm"
)

type UserResponse struct {
	models.Model
	Username              string
	Admin                 bool
	Email                 string
	Balance               float64
	Storage               int64
	Settings              models.UserSettings
	StoragePoolID         *uint
	MaxRemoteDownloads    int
	RemoteDownloadEnabled bool
	UsedStorage           int64 `json:"used_storage"`
	FileCount             int64 `json:"file_count"`
}

func (s *Service) NewUserResponse(user models.User, usedStorage int64, fileCount int64) UserResponse {
	return UserResponse{
		Model:                 user.Model,
		Username:              user.Username,
		Admin:                 user.Admin,
		Email:                 user.Email,
		Balance:               user.Balance,
		Storage:               user.Storage,
		Settings:              user.Settings,
		StoragePoolID:         user.StoragePoolID,
		MaxRemoteDownloads:    user.Settings.EffectiveMaxRemoteDownloads(),
		RemoteDownloadEnabled: user.Settings.EffectiveRemoteDownloadEnabled(),
		UsedStorage:           usedStorage,
		FileCount:             fileCount,
	}
}

func (s *Service) GetUsers(page, limit int, search string) (int, interface{}, error) {
	type UserWithUsage struct {
		models.User
		UsedStorage int64 `json:"used_storage"`
		FileCount   int64 `json:"file_count"`
	}

	var users []UserWithUsage
	var total int64

	offset := (page - 1) * limit

	query := s.Deps.DB.Model(&models.User{})

	if search != "" {
		searchTerm := "%" + search + "%"
		query = query.Where("username LIKE ? OR email LIKE ?", searchTerm, searchTerm)
	}

	if err := query.Count(&total).Error; err != nil {
		return http.StatusInternalServerError, nil, errors.New("failed to count users")
	}

	err := query.
		Select("users.*, " +
			"(SELECT COALESCE(SUM(size), 0) FROM files WHERE files.user_id = users.id AND files.deleted_at IS NULL) as used_storage, " +
			"(SELECT COUNT(id) FROM files WHERE files.user_id = users.id AND files.deleted_at IS NULL) as file_count").
		Limit(limit).
		Offset(offset).
		Scan(&users).Error

	if err != nil {
		return http.StatusInternalServerError, nil, errors.New("failed to fetch users")
	}

	userResponses := make([]UserResponse, 0, len(users))
	for _, user := range users {
		userResponses = append(userResponses, s.NewUserResponse(user.User, user.UsedStorage, user.FileCount))
	}

	return http.StatusOK, map[string]interface{}{
		"data": userResponses,
		"meta": map[string]interface{}{
			"total": total,
			"page":  page,
			"limit": limit,
		},
	}, nil
}

func (s *Service) CreateUser(username, password, email string, admin bool, storageLimit int64, balance float64, maxRemoteDownloads *int, remoteDownloadEnabled *bool, storagePoolID *uint) (int, *UserResponse, error) {
	// Check for existing username
	var count int64
	s.Deps.DB.Model(&models.User{}).Where("username = ?", username).Count(&count)
	if count > 0 {
		return http.StatusConflict, nil, errors.New("username already exists")
	}

	// Check for existing email (only if provided)
	if email != "" {
		s.Deps.DB.Model(&models.User{}).Where("email = ?", email).Count(&count)
		if count > 0 {
			return http.StatusConflict, nil, errors.New("email already exists")
		}
	}

	hash, err := helpers.HashPassword(password)
	if err != nil {
		return http.StatusInternalServerError, nil, errors.New("failed to process password")
	}

	effectiveMaxRemoteDownloads := models.DefaultMaxRemoteDownloads
	if maxRemoteDownloads != nil && *maxRemoteDownloads > 0 {
		effectiveMaxRemoteDownloads = *maxRemoteDownloads
	}
	effectiveRemoteDownloadEnabled := true
	if remoteDownloadEnabled != nil {
		effectiveRemoteDownloadEnabled = *remoteDownloadEnabled
	}
	normalizedStoragePoolID, err := s.normalizeUserStoragePoolID(storagePoolID)
	if err != nil {
		return http.StatusBadRequest, nil, err
	}

	user := models.User{
		Username:      username,
		Hash:          hash,
		Email:         email,
		Admin:         admin,
		Storage:       storageLimit,
		Balance:       balance,
		StoragePoolID: normalizedStoragePoolID,
		Settings: models.UserSettings{
			MaxRemoteDownloads:    effectiveMaxRemoteDownloads,
			RemoteDownloadEnabled: &effectiveRemoteDownloadEnabled,
		},
	}

	if result := s.Deps.DB.Create(&user); result.Error != nil {
		return http.StatusInternalServerError, nil, errors.New("failed to create user")
	}

	response := s.NewUserResponse(user, 0, 0)
	return http.StatusCreated, &response, nil
}

func (s *Service) GetUser(id uint64) (int, *UserResponse, error) {
	var user models.User
	if result := s.Deps.DB.First(&user, id); result.Error != nil {
		return http.StatusNotFound, nil, errors.New("user not found")
	}
	response := s.NewUserResponse(user, 0, 0)
	return http.StatusOK, &response, nil
}

func (s *Service) UpdateUser(id uint64, username, email string, admin *bool, storageLimit *int64, balance *float64, maxRemoteDownloads *int, remoteDownloadEnabled *bool, storagePoolID *uint) (int, *UserResponse, error) {
	var user models.User
	if result := s.Deps.DB.First(&user, id); result.Error != nil {
		return http.StatusNotFound, nil, errors.New("user not found")
	}
	updates := map[string]any{}

	if username != "" && username != user.Username {
		var count int64
		s.Deps.DB.Model(&models.User{}).Where("username = ?", username).Count(&count)
		if count > 0 {
			return http.StatusConflict, nil, errors.New("username already exists")
		}
		user.Username = username
		updates["username"] = username
	}

	if email != "" && email != user.Email {
		var count int64
		s.Deps.DB.Model(&models.User{}).Where("email = ?", email).Count(&count)
		if count > 0 {
			return http.StatusConflict, nil, errors.New("email already exists")
		}
		user.Email = email
		updates["email"] = email
	} else if email == "" && user.Email != "" {
		// Allow clearing the email if explicitly passed as empty string
		user.Email = ""
		updates["email"] = ""
	}

	if admin != nil {
		updates["admin"] = *admin
		// Compare with the persisted role in the same write: concurrent role
		// changes must revoke sessions without restoring a stale version.
		updates["session_version"] = gorm.Expr("COALESCE(session_version, 0) + CASE WHEN COALESCE(admin, 0) <> ? THEN 1 ELSE 0 END", *admin)
	}
	if storageLimit != nil {
		updates["storage"] = *storageLimit
	}
	if balance != nil {
		updates["balance"] = *balance
	}
	if maxRemoteDownloads != nil {
		user.Settings.MaxRemoteDownloads = *maxRemoteDownloads
	}
	if remoteDownloadEnabled != nil {
		user.Settings.RemoteDownloadEnabled = remoteDownloadEnabled
	}
	if maxRemoteDownloads != nil || remoteDownloadEnabled != nil {
		updates["settings"] = user.Settings
	}
	if storagePoolID != nil {
		normalized, err := s.normalizeUserStoragePoolID(storagePoolID)
		if err != nil {
			return http.StatusBadRequest, nil, err
		}
		updates["storage_pool_id"] = normalized
	}

	if result := s.Deps.DB.Model(&models.User{}).Where("id = ?", id).Updates(updates); result.Error != nil {
		return http.StatusInternalServerError, nil, errors.New("failed to update user")
	}
	if err := s.Deps.DB.First(&user, id).Error; err != nil {
		return http.StatusNotFound, nil, errors.New("user not found")
	}

	s.Deps.Cache.Delete(fmt.Sprintf("account-%d", id))
	response := s.NewUserResponse(user, 0, 0)
	return http.StatusOK, &response, nil
}

func (s *Service) normalizeUserStoragePoolID(storagePoolID *uint) (*uint, error) {
	if storagePoolID == nil || *storagePoolID == 0 {
		return nil, nil
	}
	var count int64
	if err := s.Deps.DB.Model(&models.StoragePool{}).Where("id = ?", *storagePoolID).Count(&count).Error; err != nil {
		return nil, errors.New("failed to validate storage pool")
	}
	if count == 0 {
		return nil, errors.New("storage pool not found")
	}
	value := *storagePoolID
	return &value, nil
}

func (s *Service) DeleteUser(id uint64) (int, error) {
	if result := s.Deps.DB.Delete(&models.User{}, id); result.Error != nil {
		return http.StatusInternalServerError, errors.New("failed to delete user")
	}
	return http.StatusNoContent, nil
}

func (s *Service) ResetUserPassword(id uint64, newPassword string) (int, error) {
	var user models.User
	if result := s.Deps.DB.First(&user, id); result.Error != nil {
		return http.StatusNotFound, errors.New("user not found")
	}

	hash, err := helpers.HashPassword(newPassword)
	if err != nil {
		return http.StatusInternalServerError, errors.New("failed to process password")
	}

	result := s.Deps.DB.Model(&models.User{}).Where("id = ?", id).Updates(map[string]any{
		"hash": hash, "session_version": gorm.Expr("COALESCE(session_version, 0) + 1"),
	})
	if result.Error != nil {
		return http.StatusInternalServerError, errors.New("failed to update password")
	}
	if result.RowsAffected == 0 {
		return http.StatusNotFound, errors.New("user not found")
	}

	return http.StatusOK, nil
}

func (s *Service) CheckStorageQuota(userID uint, size int64, exclude string) (int, error) {
	return CheckStorageQuotaTx(s.Deps.DB, userID, size, exclude)
}

func CheckStorageQuotaTx(db *gorm.DB, userID uint, size int64, exclude string) (int, error) {
	remaining, err := RemainingStorage(db, userID, exclude)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	if size < 0 || size > remaining {
		return http.StatusForbidden, errors.New("storage quota exceeded")
	}
	return http.StatusOK, nil
}

// RemainingStorage must run in the same transaction as the reservation or link
// insert. An import replaces its own reservation, never another user's.
func RemainingStorage(db *gorm.DB, userId uint, excludeClientUploadUUID string) (int64, error) {
	var user models.User
	if err := db.First(&user, userId).Error; err != nil {
		return 0, errors.New("failed to fetch user")
	}

	if user.Storage == 0 {
		return math.MaxInt64, nil
	}

	var usedStorage int64
	if err := db.Model(&models.Link{}).
		Joins("inner join files on files.id = links.file_id").
		Where("links.user_id = ?", userId).
		Select("COALESCE(SUM(files.size), 0)").
		Scan(&usedStorage).Error; err != nil {
		return 0, errors.New("failed to calculate used storage")
	}

	var pendingStorage int64
	query := db.Model(&models.UploadSession{}).
		Where("user_id = ?", userId).
		Where("status IN ?", []string{
			models.UploadStatusCreated,
			models.UploadStatusUploading,
			models.UploadStatusUploaded,
			models.UploadStatusImporting,
			models.UploadStatusFailed,
		})
	if excludeClientUploadUUID != "" {
		query = query.Where("client_upload_uuid != ?", excludeClientUploadUUID)
	}
	if err := query.Select("COALESCE(SUM(quota_bytes), 0)").Scan(&pendingStorage).Error; err != nil {
		return 0, errors.New("failed to calculate pending storage")
	}

	var reserved int64
	remote := db.Model(&models.RemoteDownload{}).Where("user_id = ? AND status IN ?", userId, models.ActiveRemoteDownloadStatuses())
	if id, ok := strings.CutPrefix(excludeClientUploadUUID, "remote:"); ok {
		remote = remote.Where("id <> ?", id)
	}
	if err := remote.Select("COALESCE(SUM(reserved_bytes),0)").Scan(&reserved).Error; err != nil {
		return 0, errors.New("failed to calculate reserved storage")
	}
	remaining := user.Storage
	for _, size := range []int64{usedStorage, pendingStorage, reserved} {
		if size < 0 || size >= remaining {
			return 0, nil
		}
		remaining -= size
	}
	return remaining, nil
}

// CheckUploadSessionLimit is also called inside each session creation
// transaction so simple and TUS uploads compete for the same slots.
func CheckUploadSessionLimit(db *gorm.DB, userID uint, group string, global int64) (int, error) {
	var user models.User
	if err := db.First(&user, userID).Error; err != nil {
		return http.StatusInternalServerError, err
	}
	var count int64
	query := db.Model(&models.UploadSession{}).Where("user_id = ? AND status IN ?", userID, []string{models.UploadStatusCreated, models.UploadStatusUploading, models.UploadStatusUploaded, models.UploadStatusImporting, models.UploadStatusFailed})
	if group != "" {
		query = query.Where("client_upload_uuid <> ?", group)
	}
	if err := query.Distinct("client_upload_uuid").Count(&count).Error; err != nil {
		return http.StatusInternalServerError, err
	}
	if models.UploadLimitReached(count, global, user.Settings.UploadSessionsMax) {
		return http.StatusBadRequest, errors.New("exceeded max upload sessions")
	}
	return http.StatusOK, nil
}
