package logic

import (
	"net/http"
	"testing"

	"ch/kirari04/videocms/app"
	"ch/kirari04/videocms/models"
	"ch/kirari04/videocms/storage"
)

func TestCloneFileByHashOnlyReusesAvailableRuntimeStorage(t *testing.T) {
	db := newStorageAdminTestDB(t)
	user := models.User{Username: "clone-user"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	const hash = "same-content"
	for _, file := range []models.File{
		{UserID: user.ID, UUID: "detached", Hash: hash, StorageID: "detached", StorageState: models.FileStorageUnavailable, Size: 10},
		{UserID: user.ID, UUID: "missing-runtime", Hash: hash, StorageID: "missing-runtime", StorageState: models.FileStorageAvailable, Size: 10},
	} {
		if err := db.Create(&file).Error; err != nil {
			t.Fatal(err)
		}
	}
	localStore, err := storage.NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	storageService, err := storage.NewService(models.StorageMountLocalUUID, storage.LegacyMediaLayout{}, map[string]storage.Store{
		models.StorageMountLocalUUID: localStore,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = storageService.Close() })
	service := NewService(&app.Deps{DB: db, Storage: storageService})

	status, _, err := service.CloneFileByHash(hash, 0, "duplicate.mp4", user.ID, "")
	if err == nil || status != http.StatusNotFound {
		t.Fatalf("unavailable clone result = status %d, error %v", status, err)
	}
	available := models.File{
		UserID: user.ID, UUID: "available", Hash: hash, StorageID: models.StorageMountLocalUUID, StorageState: models.FileStorageAvailable, Size: 10,
	}
	if err := db.Create(&available).Error; err != nil {
		t.Fatal(err)
	}
	if status, link, err := service.CloneFileByHash(hash, 0, "private.mp4", user.ID+1, ""); status != 404 || err == nil || link != nil {
		t.Fatal("cross-account clone accepted")
	}
	status, link, err := service.CloneFileByHash(hash, 0, "duplicate.mp4", user.ID, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("available clone result = status %d, error %v", status, err)
	}
	if link == nil || link.FileID != available.ID {
		t.Fatalf("clone link = %#v, want file %d", link, available.ID)
	}
}

func TestConcurrentClonesRespectRemoteReservation(t *testing.T) {
	db := newStorageAdminTestDB(t)
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	if err := db.AutoMigrate(&models.RemoteDownload{}, &models.UploadSession{}); err != nil {
		t.Fatal(err)
	}
	user := models.User{Username: "limited", Storage: 18}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	file := models.File{UserID: user.ID, UUID: "source", Hash: "matching", Size: 9, StorageID: "local", StorageState: models.FileStorageAvailable}
	if err := db.Create(&file).Error; err != nil {
		t.Fatal(err)
	}
	task := models.RemoteDownload{UserID: user.ID, ReservedBytes: 9, Status: models.RemoteDownloadStatusDownloading}
	if err := db.Create(&task).Error; err != nil {
		t.Fatal(err)
	}
	store, err := storage.NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stores, err := storage.NewService("local", storage.LegacyMediaLayout{}, map[string]storage.Store{"local": store})
	if err != nil {
		t.Fatal(err)
	}
	defer stores.Close()
	svc := NewService(&app.Deps{DB: db, Storage: stores})
	results := make(chan int, 2)
	for range 2 {
		go func() { status, _, _ := svc.CloneFileByHash(file.Hash, 0, "a.mp4", user.ID, ""); results <- status }()
	}
	a, b := <-results, <-results
	if min(a, b) != 200 || max(a, b) != 403 {
		t.Fatalf("concurrent clone statuses %d %d", a, b)
	}
	if remaining, err := RemainingStorage(db, user.ID, ""); err != nil || remaining != 0 {
		t.Fatal(remaining, err)
	}
	if remaining, err := RemainingStorage(db, user.ID, "remote:1"); err != nil || remaining != 9 {
		t.Fatal(remaining, err)
	}
}
