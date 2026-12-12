package controllers

import (
	downloadsvc "ch/kirari04/videocms/download"
	"ch/kirari04/videocms/helpers"
	"ch/kirari04/videocms/models"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/labstack/echo/v4"
)

const (
	downloadContainerMKV = downloadsvc.ContainerMKV
	downloadContainerMP4 = downloadsvc.ContainerMP4
)

var downloadQualityPattern = regexp.MustCompile(`^([0-9]{3,4}p|(h264))$`)

type resolvedDownloadSelection = downloadsvc.Selection

func (h *Handlers) DownloadVideoController(c echo.Context) error {
	type Request struct {
		UUID    string `validate:"required,uuid_rfc4122" param:"UUID"`
		QUALITY string `validate:"required,min=1,max=10" param:"QUALITY"`
		Stream  *bool  `validate:"omitempty,boolean" param:"STREAM"`
	}
	var requestValidation Request
	if status, err := helpers.ValidatePath(c, &requestValidation); err != nil {
		return c.String(status, err.Error())
	}

	if !downloadQualityPattern.MatchString(requestValidation.QUALITY) {
		return c.String(http.StatusBadRequest, "bad quality format")
	}
	if !h.downloadsEnabled() {
		return c.String(http.StatusBadRequest, "download disabled")
	}

	if requestValidation.Stream == nil || !*requestValidation.Stream {
		return c.String(http.StatusBadRequest, "unsupported progressive stream")
	}

	var dbLink models.Link
	if dbRes := h.Deps.DB.
		Preload("File").
		Preload("File.Subtitles").
		Preload("File.Audios").
		Preload("File.Qualitys").
		Where(&models.Link{UUID: requestValidation.UUID}).
		First(&dbLink); dbRes.Error != nil {
		return c.String(http.StatusBadRequest, "video doesn't exist")
	}
	if dbLink.File.StorageState == models.FileStorageUnavailable {
		return c.String(http.StatusServiceUnavailable, "video storage is temporarily unavailable")
	}

	selection, err := resolveDownloadSelection(
		&dbLink,
		requestValidation.QUALITY,
		downloadContainerMP4,
		true,
		false,
		nil,
		nil,
	)
	if err != nil {
		return c.String(http.StatusBadRequest, err.Error())
	}
	// Keep at most one legacy remux and its temporary output alive per server.
	if !h.progressiveDownload.TryLock() {
		return c.String(http.StatusTooManyRequests, "Download busy, try a prepared download")
	}
	defer h.progressiveDownload.Unlock()
	key := hashDownloadSelection(&dbLink, selection)
	tmpFile, err := h.progressiveDownload.open(key, func() (string, func() error, error) {
		release := h.Deps.StorageLifecycle.ReadLock(dbLink.File.StorageID)
		defer release()
		ctx, cancel := context.WithTimeout(c.Request().Context(), 10*time.Minute)
		defer cancel()
		if h.Deps.Storage == nil || h.Deps.Storage.Workspace() == nil {
			return "", nil, fmt.Errorf("download workspace unavailable")
		}
		cleanupInputs, err := downloadsvc.MaterializeSelection(ctx, h.Deps.Storage, &dbLink.File, selection)
		if err != nil {
			return "", nil, err
		}
		defer cleanupInputs()
		output, cleanup, err := h.Deps.Storage.Workspace().TempFile(ctx, "stream-download", "."+selection.Container)
		if err != nil {
			return "", nil, err
		}
		if err = output.Close(); err == nil {
			err = exec.CommandContext(ctx, "ffmpeg", downloadFFmpegArgs(selection, output.Name())...).Run()
		}
		if err != nil {
			_ = cleanup()
			return "", nil, err
		}
		return output.Name(), cleanup, nil
	})

	if err != nil {
		c.Logger().Error("Failed to open assembled download", err)
		return c.String(http.StatusInternalServerError, "failed to open prepared download")
	}
	defer tmpFile.Close()

	fileInfo, err := tmpFile.Stat()
	if err != nil {
		return c.String(http.StatusInternalServerError, "failed to inspect prepared download")
	}
	h.Logic.TrackTraffic(
		dbLink.File.UserID,
		dbLink.FileID,
		selection.Quality.ID,
		0,
		uint64(fileInfo.Size()),
	)

	fileName := fmt.Sprintf("%s[%s].mp4", safeDownloadName(dbLink.Name), requestValidation.QUALITY)
	c.Response().Header().Set("Accept-Ranges", "bytes")
	controller := http.NewResponseController(c.Response().Writer)
	if err := controller.SetWriteDeadline(time.Now().Add(30 * time.Minute)); err == nil {
		defer controller.SetWriteDeadline(time.Time{})
	}
	http.ServeContent(c.Response(), c.Request(), fileName, time.Now(), tmpFile)
	return nil
}

func resolveDownloadSelection(
	dbLink *models.Link,
	qualityName string,
	container string,
	streaming bool,
	customSelection bool,
	audioUUIDs []string,
	subtitleUUIDs []string,
) (*resolvedDownloadSelection, error) {
	return downloadsvc.ResolveSelection(
		dbLink,
		qualityName,
		container,
		streaming,
		customSelection,
		audioUUIDs,
		subtitleUUIDs,
	)
}

func downloadFFmpegArgs(selection *resolvedDownloadSelection, outputPath string) []string {
	return downloadsvc.FFmpegArgs(selection, outputPath, false)
}

func safeDownloadName(name string) string {
	safe := regexp.MustCompile(`[^a-zA-Z0-9]+`).ReplaceAllString(name, "-")
	safe = strings.Trim(safe, "-")
	if safe == "" {
		return "video"
	}
	return safe
}

// Cache only the most recent selection for range requests. The caller holds
// the mutex until ServeContent returns so eviction never removes a live file.
type progressiveCache struct {
	sync.Mutex
	key, path string
	cleanup   func() error
	timer     *time.Timer
}

func (p *progressiveCache) open(key string, prepare func() (string, func() error, error)) (*os.File, error) {
	if p.key == key && p.cleanup != nil {
		if file, err := os.Open(p.path); err == nil {
			return file, nil
		}
	}
	if p.cleanup != nil {
		p.timer.Stop()
		_ = p.cleanup()
		p.cleanup = nil
	}
	path, cleanup, err := prepare()
	if err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		_ = cleanup()
		return nil, err
	}
	p.key, p.path, p.cleanup = key, path, cleanup
	p.timer = time.AfterFunc(time.Minute, func() {
		p.Lock()
		defer p.Unlock()
		if p.path == path && p.cleanup != nil {
			_ = p.cleanup()
			p.cleanup = nil
		}
	})
	return file, nil
}
