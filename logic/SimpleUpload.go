package logic

import (
	"ch/kirari04/videocms/models"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"gorm.io/gorm"
)

func (s *Service) SimpleUpload(parentFolderID uint, name string, file io.Reader, fileSize int64, userID uint) (status int, response *models.Link, err error) {
	// check if user is blocked by another asynchronous user operation
	if !s.Deps.RequestGate.TryStart(userID) {
		return http.StatusTooManyRequests, nil, errors.New("wait until the previous delete request finished")
	}
	defer s.Deps.RequestGate.End(userID)

	// check parent folder
	if status, err := ValidateFolderDestination(s.Deps.DB, parentFolderID, userID); err != nil {
		return status, nil, err
	}

	// check storage quota
	if maxSize := s.Config().MaxUploadFilesize; fileSize < 0 || (maxSize > 0 && fileSize > maxSize) {
		return http.StatusRequestEntityTooLarge, nil, errors.New("maximum upload size exceeded")
	}
	file = io.LimitReader(file, fileSize+1)
	if status, err := s.CheckStorageQuota(userID, fileSize, ""); err != nil {
		return status, nil, err
	}

	// check upload session limit (to maintain consistency with resumable upload)
	if status, err := CheckUploadSessionLimit(s.Deps.DB, userID, "", s.Config().MaxUploadSessions); err != nil {
		return status, nil, err
	}
	// create temp file
	uploadUUID := uuid.NewString()
	tempPath := fmt.Sprintf("%s/%s.tmp", s.Config().FolderVideoUploadsPriv, uploadUUID)
	dst, err := os.OpenFile(tempPath, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		log.Printf("Failed to create temp upload file: %v", err)
		return http.StatusInternalServerError, nil, echo.ErrInternalServerError
	}

	// ensure cleanup if something fails before CreateFile
	defer func() {
		if err != nil {
			os.Remove(tempPath)
		}
	}()

	// stream content
	written, err := io.Copy(dst, file)
	dst.Close()
	if err != nil {
		log.Printf("Failed to stream upload: %v", err)
		return http.StatusInternalServerError, nil, echo.ErrInternalServerError
	}

	// Verify size (security/integrity check)
	if written != fileSize {
		return http.StatusBadRequest, nil, fmt.Errorf("uploaded size mismatch")
	}

	// Create a dummy upload session for tracking (matches parity with chunked)
	expiresAt := time.Now().Add(models.UploadRetention)
	session := models.UploadSession{
		Name:             name,
		UUID:             uploadUUID,
		ClientUploadUUID: uploadUUID,
		Protocol:         models.UploadProtocolSimple,
		Kind:             models.UploadKindSingle,
		Status:           models.UploadStatusUploaded,
		Size:             fileSize,
		Offset:           fileSize,
		QuotaBytes:       fileSize,
		PartCount:        1,
		StoragePath:      tempPath,
		ParentFolderID:   parentFolderID,
		UserID:           userID,
		ExpiresAt:        &expiresAt,
	}
	status = http.StatusInternalServerError
	if err := s.Deps.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		if status, err = CheckUploadSessionLimit(tx, userID, "", s.Config().MaxUploadSessions); err != nil {
			return err
		}
		if status, err = CheckStorageQuotaTx(tx, userID, fileSize, ""); err != nil {
			return err
		}
		if status, err = ValidateFolderDestination(tx, parentFolderID, userID); err != nil {
			return err
		}
		status = http.StatusInternalServerError
		return tx.Create(&session).Error
	}); err != nil {
		return status, nil, err
	}

	// Track upload
	s.TrackUpload(userID, 0, session.ID, uint64(fileSize))

	// finalize with CreateFile
	status, dbLink, cloned, err := s.CreateFile(&tempPath, parentFolderID, name, uploadUUID, fileSize, userID, uploadUUID)

	// cleanup dummy session
	defer s.Deps.DB.Delete(&session)

	if err != nil {
		return status, nil, err
	}

	if cloned {
		os.Remove(tempPath)
	}

	// Update UploadLog with FileID
	s.Deps.DB.Model(&models.UploadLog{}).Where("upload_session_id = ?", session.ID).Update("file_id", dbLink.FileID)
	s.Deps.DB.Model(&session).Updates(map[string]interface{}{
		"status":  models.UploadStatusDone,
		"file_id": dbLink.FileID,
		"link_id": dbLink.ID,
	})

	return http.StatusOK, dbLink, nil
}
