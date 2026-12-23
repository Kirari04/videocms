package tusupload

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ch/kirari04/videocms/app"
	"ch/kirari04/videocms/background"
	"ch/kirari04/videocms/logic"
	"ch/kirari04/videocms/models"

	"github.com/google/uuid"
	"github.com/tus/tusd/v2/pkg/filestore"
	tusd "github.com/tus/tusd/v2/pkg/handler"
)

// setupLifecycleTest adds a background runtime that accepts jobs without running them.
func setupLifecycleTest(t *testing.T) tusTestEnv {
	t.Helper()
	env := setupTusTest(t)
	if err := background.Migrate(env.db); err != nil {
		t.Fatal(err)
	}
	env.deps.Background = background.New(env.db, background.Options{})
	return env
}

func (env tusTestEnv) startUpload(t *testing.T, size int64) string {
	t.Helper()
	rec := createTusUploadRequest(t, env, size, map[string]string{"filename": "movie.mp4"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	id := path.Base(rec.Header().Get("Location"))
	waitForTusStoragePath(t, env, id)
	return id
}

func (env tusTestEnv) request(method, id, offset, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, BasePath+id, strings.NewReader(body))
	setTusAuthHeaders(req, env.token)
	if method == http.MethodPatch {
		req.Header.Set("Content-Type", "application/offset+octet-stream")
		req.Header.Set("Upload-Offset", offset)
	}
	rec := httptest.NewRecorder()
	env.svc.ServeHTTP(rec, req)
	return rec
}

func (env tusTestEnv) patch(t *testing.T, id, offset, body string) {
	t.Helper()
	if rec := env.request(http.MethodPatch, id, offset, body); rec.Code != http.StatusNoContent {
		t.Fatalf("patch: %d %s", rec.Code, rec.Body.String())
	}
}

func (env tusTestEnv) session(t *testing.T, id string) models.UploadSession {
	t.Helper()
	var session models.UploadSession
	if err := env.db.Unscoped().Where("tus_id = ?", id).First(&session).Error; err != nil {
		t.Fatal(err)
	}
	return session
}

func (env tusTestEnv) waitForStatus(t *testing.T, id, status string) {
	t.Helper()
	waitFor(t, func() bool { return env.session(t, id).Status == status })
}

// deliver returns once the consumer has processed the event: the channel is
// unbuffered, so the trailing no-op is only accepted afterwards.
func deliver(events chan tusd.HookEvent, info tusd.FileInfo) {
	events <- tusd.HookEvent{Upload: info}
	events <- tusd.HookEvent{Upload: tusd.FileInfo{ID: "unknown"}}
}

func (env tusTestEnv) insertSession(t *testing.T, session models.UploadSession) models.UploadSession {
	t.Helper()
	session.UUID, session.UserID, session.Name = uuid.NewString(), env.user.ID, "movie.mp4"
	if session.ClientUploadUUID == "" {
		session.ClientUploadUUID = uuid.NewString()
	}
	if session.Kind == "" {
		session.Kind = models.UploadKindSingle
	}
	if session.Protocol == "" {
		session.Protocol = models.UploadProtocolTus
	}
	if err := env.db.Create(&session).Error; err != nil {
		t.Fatal(err)
	}
	return session
}

func writeTestFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertRemoved(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("%s should be removed, err=%v", path, err)
	}
}

func TestLateProgressKeepsUploadFinalizable(t *testing.T) {
	env := setupLifecycleTest(t)
	id := env.startUpload(t, 5)
	env.patch(t, id, "0", "hello")
	env.waitForStatus(t, id, models.UploadStatusUploaded)

	deliver(env.svc.tusHandler.UploadProgress, tusd.FileInfo{ID: id, Size: 5, Offset: 5})
	if status := env.session(t, id).Status; status != models.UploadStatusUploaded {
		t.Fatalf("late progress changed the status to %q", status)
	}
	if _, _, status, err := env.svc.EnqueueFinalize(context.Background(), id, env.user.ID); err != nil || status != http.StatusAccepted {
		t.Fatalf("finalize: %d %v", status, err)
	}
}

func TestLateEventsDoNotDisturbImport(t *testing.T) {
	env := setupLifecycleTest(t)
	id := env.startUpload(t, 5)
	for _, status := range []string{models.UploadStatusImporting, models.UploadStatusFailed} {
		if err := env.db.Model(&models.UploadSession{}).Where("tus_id = ?", id).
			Updates(map[string]any{"status": status, "storage_path": "moved"}).Error; err != nil {
			t.Fatal(err)
		}
		info := tusd.FileInfo{ID: id, Size: 5, Offset: 5, Storage: map[string]string{filestore.StorageKeyPath: "original"}}
		deliver(env.svc.tusHandler.UploadProgress, info)
		deliver(env.svc.tusHandler.CompleteUploads, info)
		if got := env.session(t, id); got.Status != status || got.StoragePath != "moved" {
			t.Fatalf("late events changed a session in %q to %q at %q", status, got.Status, got.StoragePath)
		}
	}
}

func TestReorderedProgressKeepsOffsetAndLogsBytesOnce(t *testing.T) {
	env := setupLifecycleTest(t)
	id := env.startUpload(t, 10)
	for _, offset := range []int64{6, 3, 8} {
		deliver(env.svc.tusHandler.UploadProgress, tusd.FileInfo{ID: id, Size: 10, Offset: offset})
		if offset == 3 && env.session(t, id).Offset != 6 {
			t.Fatalf("offset moved backwards to %d", env.session(t, id).Offset)
		}
	}
	deliver(env.svc.tusHandler.CompleteUploads, tusd.FileInfo{ID: id, Size: 10, Offset: 10})
	var logged int64
	if err := env.db.Model(&models.UploadLog{}).Select("COALESCE(SUM(bytes), 0)").Scan(&logged).Error; err != nil {
		t.Fatal(err)
	}
	if logged != 10 {
		t.Fatalf("logged %d bytes for a 10 byte upload", logged)
	}
}

func TestFinalizeUsesStoredFileWhenCompletionWasNotRecorded(t *testing.T) {
	env := setupLifecycleTest(t)
	data := writeTestFile(t, filepath.Join(env.root, "complete"), "hello")
	for _, status := range []string{models.UploadStatusCreated, models.UploadStatusUploading} {
		session := env.insertSession(t, models.UploadSession{TusID: uuid.NewString(), Status: status, Size: 5, StoragePath: data})
		if _, _, code, err := env.svc.EnqueueFinalize(context.Background(), session.TusID, env.user.ID); err != nil || code != http.StatusAccepted {
			t.Fatalf("%s: finalize: %d %v", status, code, err)
		}
		if got := env.session(t, session.TusID); got.Status != models.UploadStatusUploaded || got.Offset != 5 {
			t.Fatalf("%s: completion was not recorded: %s %d", status, got.Status, got.Offset)
		}
	}
}

func TestEarlyFinalizeDoesNotFailRunningUpload(t *testing.T) {
	env := setupLifecycleTest(t)
	id := env.startUpload(t, 10)
	env.patch(t, id, "0", "hello")
	if status, _, err := env.svc.Finalize(id, env.user.ID); err == nil || status != http.StatusConflict {
		t.Fatalf("legacy finalize: %d %v", status, err)
	}
	if _, _, status, err := env.svc.EnqueueFinalize(context.Background(), id, env.user.ID); err == nil || status != http.StatusConflict {
		t.Fatalf("finalize: %d %v", status, err)
	}
	if status := env.session(t, id).Status; status == models.UploadStatusFailed {
		t.Fatal("early finalize marked a running upload as failed")
	}
	env.patch(t, id, "5", "world")
	env.waitForStatus(t, id, models.UploadStatusUploaded)
}

func TestFinalizeKeepsQueuedUploadFromExpiring(t *testing.T) {
	env := setupLifecycleTest(t)
	soon := time.Now().Add(time.Minute)
	data := writeTestFile(t, filepath.Join(env.root, "queued"), "hello")
	session := env.insertSession(t, models.UploadSession{TusID: "queued", Status: models.UploadStatusUploaded, Size: 5, StoragePath: data, ExpiresAt: &soon})
	if _, _, _, err := env.svc.EnqueueFinalize(context.Background(), session.TusID, env.user.ID); err != nil {
		t.Fatal(err)
	}
	if got := env.session(t, session.TusID).ExpiresAt; got == nil || time.Until(*got) < models.UploadRetention-time.Minute {
		t.Fatalf("queued upload expires at %v", got)
	}
}

func TestDeleteRemovesFailedUploadAfterItsFileMoved(t *testing.T) {
	env := setupLifecycleTest(t)
	env.deps.RequestGate = app.NewRequestGate()
	id := env.startUpload(t, 5)
	env.patch(t, id, "0", "hello")
	env.waitForStatus(t, id, models.UploadStatusUploaded)
	// The content is not a video, so the import fails after moving the file.
	if _, _, err := env.svc.Finalize(id, env.user.ID); err == nil {
		t.Fatal("expected the import to fail")
	}
	failed := env.session(t, id)
	if failed.Status != models.UploadStatusFailed || !strings.Contains(failed.StoragePath, "import-") {
		t.Fatalf("unexpected failed session: %s %s", failed.Status, failed.StoragePath)
	}
	if status, err := logic.CheckUploadSessionLimit(env.db, env.user.ID, "", 1); err == nil {
		t.Fatalf("failed upload should hold its slot, status=%d", status)
	}

	if rec := env.request(http.MethodDelete, id, "", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	assertRemoved(t, failed.StoragePath)
	assertRemoved(t, failed.InfoPath)
	if got := env.session(t, id); got.Status != models.UploadStatusCanceled || got.DeletedAt == nil || !got.DeletedAt.Valid {
		t.Fatalf("session was not removed: %+v", got)
	}
	if _, err := logic.CheckUploadSessionLimit(env.db, env.user.ID, "", 1); err != nil {
		t.Fatalf("slot was not released: %v", err)
	}
}

func TestCanceledImportReleasesSession(t *testing.T) {
	env := setupLifecycleTest(t)
	data := writeTestFile(t, filepath.Join(env.root, "canceled"), "hello")
	session := env.insertSession(t, models.UploadSession{TusID: "canceled", Status: models.UploadStatusUploaded, Size: 5, StoragePath: data})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := env.svc.ResumeFinalizeContext(ctx, session.TusID, env.user.ID); err == nil {
		t.Fatal("expected cancellation")
	}
	if status := env.session(t, session.TusID).Status; status != models.UploadStatusUploaded {
		t.Fatalf("canceled import left the session in %q", status)
	}
}

func TestCleanupChecksCurrentStateAndRetriesFailures(t *testing.T) {
	env := setupLifecycleTest(t)
	past, future := time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
	data := writeTestFile(t, filepath.Join(env.root, "extended"), "hello")
	stale := env.insertSession(t, models.UploadSession{TusID: "extended", Status: models.UploadStatusUploaded, StoragePath: data, ExpiresAt: &past})
	// An import claims the session after cleanup has listed it.
	if err := env.db.Model(&models.UploadSession{}).Where("id = ?", stale.ID).
		Updates(map[string]any{"status": models.UploadStatusImporting, "expires_at": future}).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.svc.expireSession(&stale); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(data); err != nil {
		t.Fatalf("cleanup removed a file that is being imported: %v", err)
	}

	blocked := filepath.Join(env.root, "blocked")
	if err := os.MkdirAll(filepath.Join(blocked, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	env.insertSession(t, models.UploadSession{TusID: "blocked", Status: models.UploadStatusFailed, StoragePath: blocked, ExpiresAt: &past})
	if err := env.svc.CleanupExpiredOnceE(); err == nil {
		t.Fatal("expected the removal failure to be reported")
	}
	if err := os.Remove(filepath.Join(blocked, "child")); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.CleanupExpiredOnceE(); err != nil {
		t.Fatalf("retry: %v", err)
	}
	assertRemoved(t, blocked)
}

func TestCleanupExpiresAbandonedSimpleUploads(t *testing.T) {
	env := setupLifecycleTest(t)
	old, recent := time.Now().Add(-2*models.UploadRetention), time.Now()
	for name, test := range map[string]struct {
		status, job string
		updated     time.Time
		removed     bool
	}{
		"old-failed":    {models.UploadStatusFailed, "job", old, true},
		"old-unqueued":  {models.UploadStatusUploaded, "", old, true},
		"old-queued":    {models.UploadStatusUploaded, "job", old, false},
		"recent-failed": {models.UploadStatusFailed, "job", recent, false},
	} {
		t.Run(name, func(t *testing.T) {
			data := writeTestFile(t, filepath.Join(env.root, name), "hello")
			session := env.insertSession(t, models.UploadSession{Protocol: models.UploadProtocolSimple, Status: test.status, BackgroundJobID: test.job, StoragePath: data})
			if err := env.db.Model(&session).UpdateColumn("updated_at", test.updated).Error; err != nil {
				t.Fatal(err)
			}
			if err := env.svc.CleanupExpiredOnceE(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(data); os.IsNotExist(err) != test.removed {
				t.Fatalf("removed=%v, want %v", os.IsNotExist(err), test.removed)
			}
		})
	}
}
