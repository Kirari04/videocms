package logic

import (
	"ch/kirari04/videocms/config"
	"ch/kirari04/videocms/helpers"
	"ch/kirari04/videocms/models"
	"ch/kirari04/videocms/storage"
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"gopkg.in/vansante/go-ffprobe.v2"
	"gorm.io/gorm"
)

func (s *Service) CreateFile(fromFile *string, toFolder uint, fileName string, fileId string, fileSize int64, userId uint, excludeSessionUUID string) (status int, newFile *models.Link, cloned bool, err error) {
	return s.CreateFileContext(context.Background(), fromFile, toFolder, fileName, fileId, fileSize, userId, excludeSessionUUID)
}

func (s *Service) CreateFileContext(ctx context.Context, fromFile *string, toFolder uint, fileName string, fileId string, fileSize int64, userId uint, excludeSessionUUID string) (status int, newFile *models.Link, cloned bool, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if creationKey := uploadCreationKey(userId, excludeSessionUUID); creationKey != "" {
		var existing models.Link
		status = http.StatusInternalServerError
		err := s.Deps.DB.Transaction(func(tx *gorm.DB) error {
			if err := tx.Where("creation_key = ?", creationKey).First(&existing).Error; err != nil {
				return err
			}
			if existing.UserID != userId {
				status = http.StatusForbidden
				return errors.New("upload result belongs to another user")
			}
			if destinationStatus, err := ValidateFolderDestination(tx, existing.ParentFolderID, existing.UserID); err != nil {
				status = destinationStatus
				return err
			}
			return nil
		})
		if err == nil {
			return http.StatusOK, &existing, true, nil
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return status, nil, false, err
		}
	}
	if status, err := ValidateFolderDestination(s.Deps.DB, toFolder, userId); err != nil {
		return status, nil, false, err
	}

	// obtain hash from file
	FileHash, err := helpers.HashFileContext(ctx, *fromFile)
	if err != nil {
		log.Printf("Failed to create hash from file: %v", err)
		return http.StatusInternalServerError, nil, false, echo.ErrInternalServerError
	}

	// check file hash with database
	status, newLink, err := s.CloneFileByHash(FileHash, toFolder, fileName, userId, excludeSessionUUID)
	if err == nil {
		return status, newLink, true, err
	}
	if status != http.StatusNotFound {
		return status, nil, false, err
	}

	// check storage quota for new file
	if status, err := s.CheckStorageQuota(userId, fileSize, excludeSessionUUID); err != nil {
		return status, nil, false, err
	}

	// run file through ffmpeg so the metadata is more accurate
	nameSplits := strings.Split(fileName, ".")
	fileExt := nameSplits[len(nameSplits)-1]

	// check if file extension is supported
	if !slices.Contains(config.EXTENSIONS, strings.ToLower(fileExt)) {
		return http.StatusBadRequest, nil, false, errors.New("Video extension is not supported")
	}

	if !strings.EqualFold(filepath.Ext(*fromFile), "."+fileExt) {
		oldOutPath := *fromFile
		newOutPath := fmt.Sprintf("%s.%s", oldOutPath, fileExt)
		if err := os.Rename(oldOutPath, newOutPath); err != nil {
			log.Printf("Failed to name imported source file %s: %v\n", oldOutPath, err)
			return http.StatusInternalServerError, nil, false, echo.ErrInternalServerError
		}
		*fromFile = newOutPath
	}

	// ffprobe context
	probeCtx, cancelFn := context.WithTimeout(ctx, 30*time.Second)
	defer cancelFn()

	// probe file
	data, err := ffprobe.ProbeURL(probeCtx, *fromFile, helpers.MediaInputOptions()...)
	if err != nil {
		// log.Printf("Error getting data using ffprobe: %v", err)
		// return http.StatusInternalServerError, nil, false, echo.ErrInternalServerError
		return http.StatusBadRequest, nil, false, errors.New("Invalid data found when processing video")
	}
	// proobe type
	dataStreams := data.StreamType(ffprobe.StreamAny)
	dataSubtitleStreams := data.StreamType(ffprobe.StreamSubtitle)
	// declare needed informations
	var videoStream ffprobe.Stream
	var subtitleStreams []ffprobe.Stream
	var audioStreams []ffprobe.Stream
	var avgFramerate float64
	videoDuration := data.Format.Duration().Seconds()
	hasVideoStream := false

	if videoDuration == 0 || videoDuration > 60*60*10 {
		return http.StatusBadRequest, nil, false, errors.New("invalid video duration")
	}

	// loop over streams in file
	for _, streamInfo := range dataStreams {
		if streamInfo.CodecType == "video" {
			videoStream = streamInfo
			hasVideoStream = true
		}

		if streamInfo.CodecType == "audio" {
			audioStreams = append(audioStreams, streamInfo)
		}
	}

	//loop over subtitles in file
	for _, streamInfo := range dataSubtitleStreams {
		subtitleStreams = append(subtitleStreams, streamInfo)
	}

	//check if video stream exists
	if !hasVideoStream {
		return http.StatusBadRequest, nil, false, errors.New("uploaded file doesn't contain any video stream")
	}

	// set average framerate
	if rawAvgFramerateObj := strings.Split(videoStream.AvgFrameRate, "/"); len(rawAvgFramerateObj) == 2 {
		a, errA := strconv.ParseFloat(rawAvgFramerateObj[0], 64)
		b, errB := strconv.ParseFloat(rawAvgFramerateObj[1], 64)
		if a > 0 && b > 0 && errA == nil && errB == nil {
			avgFramerate = a / b
		}
	}

	// check average framerate
	if avgFramerate > 120 || avgFramerate < 0 {
		return http.StatusBadRequest, nil, false, errors.New("invalid video framerate")
	}

	// check video stream data (resolution)
	if videoStream.Height == 0 || videoStream.Width == 0 {
		log.Printf(
			"Error getting valid videoStream data: type: %v size: %vx%v",
			videoStream.CodecType,
			videoStream.Width,
			videoStream.Height,
		)
		return http.StatusInternalServerError, nil, false, echo.ErrInternalServerError
	}

	// check if resolution is in scope of supported sizes
	if videoStream.Height > 8000 || videoStream.Width > 8000 {
		return http.StatusBadRequest, nil, false, errors.New("video resolution is too high")
	}
	if videoStream.Height < 50 || videoStream.Width < 50 {
		return http.StatusBadRequest, nil, false, errors.New("video resolution is too low")
	}

	// declare required variables for database insert
	videoHeight := videoStream.Height
	videoWidth := videoStream.Width

	if videoDuration == 0 {
		log.Printf("Error getting videoDuration: %v %v", err, dataStreams)
		return http.StatusInternalServerError, nil, false, echo.ErrInternalServerError
	}

	if s.Deps == nil || s.Deps.Storage == nil || s.Deps.Storage.Layout() == nil {
		return http.StatusInternalServerError, nil, false, storage.ErrStoreNotConfigured
	}
	sourceFileName := "original." + strings.ToLower(fileExt)
	sourceKey, err := s.Deps.Storage.Layout().Source(fileId, sourceFileName)
	if err != nil {
		return http.StatusInternalServerError, nil, false, err
	}
	storeID, storagePoolID, releaseStore, err := s.publishUploadSourceWithPool(ctx, userId, sourceKey, *fromFile)
	if err != nil {
		log.Printf("Failed to publish source file to storage pool: %v", err)
		return http.StatusInternalServerError, nil, false, echo.ErrInternalServerError
	}
	defer func() {
		if releaseStore != nil {
			releaseStore()
		}
	}()
	sourceOwnedByRecord := false
	defer func() {
		if !sourceOwnedByRecord {
			if store, storeErr := s.Deps.Storage.StoreOrDefault(storeID); storeErr == nil {
				_ = store.Delete(context.Background(), sourceKey)
			}
		}
	}()

	thumbnailFileName := "4x4.webp"
	var dbFile models.File
	var dbLink models.Link
	// create an transaction consisting of the file and its link
	// a transaction is necessary so the service Deleter wont mark an file as unreferenced by accident
	status = http.StatusInternalServerError
	if err := s.Deps.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		if status, err = CheckStorageQuotaTx(tx, userId, fileSize, excludeSessionUUID); err != nil {
			return err
		}
		if status, err = ValidateFolderDestination(tx, toFolder, userId); err != nil {
			return err
		}
		status = http.StatusInternalServerError
		dbFile = models.File{
			UUID:          fileId,
			Hash:          FileHash,
			Thumbnail:     thumbnailFileName,
			StorageID:     storeID,
			StoragePoolID: &storagePoolID,
			StorageState:  models.FileStorageAvailable,
			SourceKey:     sourceKey.String(),
			Folder:        fmt.Sprintf("%s/%s", s.Config().FolderVideoQualitysPriv, fileId),
			UserID:        userId,
			Height:        int64(videoHeight),
			Width:         int64(videoWidth),
			Duration:      videoDuration,
			AvgFrameRate:  avgFramerate,
			Size:          fileSize,
		}
		if err := tx.Create(&dbFile).Error; err != nil {
			return err
		}
		dbLink = models.Link{
			UUID:           uuid.NewString(),
			CreationKey:    uploadCreationKey(userId, excludeSessionUUID),
			Name:           fileName,
			ParentFolderID: toFolder,
			UserID:         userId,
			FileID:         dbFile.ID,
		}
		if err := tx.Create(&dbLink).Error; err != nil {
			return err
		}
		return nil
	}); err != nil {
		log.Printf("Error saving file & link in database: %v", err)
		if status != http.StatusInternalServerError {
			return status, nil, false, err
		}
		return http.StatusInternalServerError, nil, false, echo.ErrInternalServerError
	}
	sourceOwnedByRecord = true
	releaseStore()
	releaseStore = nil

	// save subtitle data to database so they can be converted later
	for index, subtitleStream := range subtitleStreams {
		// generate subtitle name
		var subtitleName = fmt.Sprintf("Subtitle %v", index+1)
		if autoName := subtitleStream.Tags.Title; autoName != "" && len(autoName) < 20 {
			subtitleName = autoName
		}

		// detect subtitle language
		var subtitleLang = "eng"
		if autoLang := subtitleStream.Tags.Language; autoLang != "" && len(autoLang) < 10 {
			subtitleLang = autoLang
		}
		subtitleName = helpers.SafeMediaLabel(subtitleName, fmt.Sprintf("Subtitle %v", index+1), 120)
		subtitleLang = helpers.SafeMediaLabel(subtitleLang, "und", 10)

		// log.Printf("subtitleName: %s / subtitleLang: %s", subtitleStream.Tags.Title, subtitleStream.Tags.Language)
		for _, subOpt := range models.AvailableSubtitles {
			// generate unique identifier for subtitle
			subtitleId := uuid.NewString()

			// save subtitle data to database
			dbSubtitle := models.Subtitle{
				UUID:          subtitleId,
				Name:          subtitleName,
				Lang:          subtitleLang,
				Index:         index,
				Codec:         subOpt.Codec,
				Type:          subOpt.Type,
				OutputFile:    subOpt.OutputFile,
				FileID:        dbFile.ID,
				Path:          fmt.Sprintf("%s/%s/%s", s.Config().FolderVideoQualitysPriv, dbFile.UUID, subtitleId),
				OriginalCodec: subtitleStream.CodecName,
				Encoding:      false,
				Failed:        false,
				Ready:         false,
				Error:         "",
			}
			if res := s.Deps.DB.Create(&dbSubtitle); res.Error != nil {
				log.Printf("Error saving Subtitle in database: %v", res.Error)
				return http.StatusInternalServerError, nil, false, echo.ErrInternalServerError
			}
		}

	}

	// save audio data to database so they can be converted later
	for index, audioStream := range audioStreams {
		// generate  audio name
		var audioName = fmt.Sprintf("Audio %v", index+1)
		if autoName, err := audioStream.TagList.GetString("title"); err == nil && autoName != "" {
			audioName = autoName
		}
		// detect  audio language
		var audioLang = "en"
		if autoLang, err := audioStream.TagList.GetString("language"); err == nil && autoLang != "" && len(autoLang) < 10 {
			audioLang = autoLang
		}
		audioName = helpers.SafeMediaLabel(audioName, fmt.Sprintf("Audio %v", index+1), 120)
		audioLang = helpers.SafeMediaLabel(audioLang, "und", 10)

		// log.Printf(" audioName: %s /  audioLang: %s", audioName, audioLang)

		for _, audioOpt := range models.AvailableAudios {
			// generate unique identifier for  audio
			audioId := uuid.NewString()

			// save  audio data to database
			if res := s.Deps.DB.Create(&models.Audio{
				UUID:          audioId,
				Name:          audioName,
				Lang:          audioLang,
				Index:         index,
				Codec:         audioOpt.Codec,
				Type:          audioOpt.Type,
				OutputFile:    audioOpt.OutputFile,
				FileID:        dbFile.ID,
				Path:          fmt.Sprintf("%s/%s/%s", s.Config().FolderVideoQualitysPriv, dbFile.UUID, audioId),
				OriginalCodec: audioStream.CodecName,
				Encoding:      false,
				Failed:        false,
				Ready:         false,
				Error:         "",
			}); res.Error != nil {
				log.Printf("Error saving Audio in database: %v", res.Error)
				return http.StatusInternalServerError, nil, false, echo.ErrInternalServerError
			}
		}
	}

	// add qualitys to database so they can be converted later
	for _, qualityOpt := range s.Qualities() {
		if !qualityOpt.Enabled {
			continue
		}
		qualityPath := fmt.Sprintf("%s/%s/%s", s.Config().FolderVideoQualitysPriv, fileId, qualityOpt.FolderName)
		// switch framerate if too high
		var qualityFrameRate float64 = 0
		if avgFramerate > float64(s.Config().MaxFramerate) {
			qualityFrameRate = float64(s.Config().MaxFramerate)
		}

		if float64(videoWidth/videoHeight) > float64(16/9) {
			// smaller than 16:9 ratio should be fixed by height
			if qualityOpt.Width <= int64(videoWidth) {
				if res := s.Deps.DB.Create(&models.Quality{
					FileID: dbFile.ID,
					Name:   qualityOpt.Name,
					Width:  int64(math.RoundToEven((float64(videoWidth)/(float64(videoHeight)/float64(qualityOpt.Height)))/2) * 2),
					Height: int64(math.RoundToEven(float64(qualityOpt.Height)/2) * 2),

					VideoBitrate:   qualityOpt.VideoBitrate,
					AudioBitrate:   qualityOpt.AudioBitrate,
					Profile:        qualityOpt.Profile,
					Level:          qualityOpt.Level,
					CodecStringAVC: qualityOpt.CodecStringAVC,
					Crf:            qualityOpt.Crf,

					Type:         qualityOpt.Type,
					Muted:        qualityOpt.Muted,
					AvgFrameRate: qualityFrameRate,
					Path:         qualityPath,
					OutputFile:   qualityOpt.OutputFile,
					Encoding:     false,
					Failed:       false,
					Ready:        false,
					Error:        "",
				}); res.Error != nil {
					log.Printf("Error saving quality in database: %v\n", res.Error)
					return http.StatusInternalServerError, nil, false, echo.ErrInternalServerError
				}
			}
		} else {
			// bigger than 16:9 ratio should be fixed by width
			if qualityOpt.Height <= int64(videoHeight) {
				if res := s.Deps.DB.Create(&models.Quality{
					FileID: dbFile.ID,
					Name:   qualityOpt.Name,
					Width:  int64(math.RoundToEven(float64(qualityOpt.Width)/2) * 2),
					Height: int64(math.RoundToEven((float64(videoHeight)/(float64(videoWidth)/float64(qualityOpt.Width)))/2) * 2),

					VideoBitrate:   qualityOpt.VideoBitrate,
					AudioBitrate:   qualityOpt.AudioBitrate,
					Profile:        qualityOpt.Profile,
					Level:          qualityOpt.Level,
					CodecStringAVC: qualityOpt.CodecStringAVC,
					Crf:            qualityOpt.Crf,
					Type:           qualityOpt.Type,
					Muted:          qualityOpt.Muted,
					AvgFrameRate:   qualityFrameRate,
					Path:           qualityPath,
					OutputFile:     qualityOpt.OutputFile,
					Encoding:       false,
					Failed:         false,
					Ready:          false,
					Error:          "",
				}); res.Error != nil {
					log.Printf("Error saving quality in database: %v\n", res.Error)
					return http.StatusInternalServerError, nil, false, echo.ErrInternalServerError
				}
			}
		}
	}

	if err := os.Remove(*fromFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("Failed to remove imported source path %s: %v", *fromFile, err)
		if updateErr := s.Deps.DB.Model(&dbFile).Update("path", *fromFile).Error; updateErr != nil {
			log.Printf("Failed to retain source cleanup path for file %d: %v", dbFile.ID, updateErr)
		}
	}

	// return link to file
	return http.StatusOK, &dbLink, false, nil
}
