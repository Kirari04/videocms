package controllers

import (
	"ch/kirari04/videocms/auth"
	"ch/kirari04/videocms/helpers"
	"ch/kirari04/videocms/middlewares"
	"ch/kirari04/videocms/models"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
)

const (
	PlayerStateReady           = "ready"
	PlayerStateEncoding        = "encoding"
	PlayerStateQueued          = "queued"
	PlayerStateFailed          = "failed"
	PlayerStateCaptchaRequired = "captcha_required"
	PlayerStateUnavailable     = "storage_unavailable"
	PlayerStateNotFound        = "not_found"
)

type PlayerStatusTask struct {
	Type     string  `json:"type"`
	Name     string  `json:"name"`
	Status   string  `json:"status"`
	Progress float64 `json:"progress"`
}

type PlayerStatusResponse struct {
	UUID               string             `json:"uuid"`
	Ready              bool               `json:"ready"`
	State              string             `json:"state"`
	Message            string             `json:"message"`
	PlaybackProgress   float64            `json:"playback_progress"`
	ActiveTaskProgress float64            `json:"active_task_progress"`
	ReadyQualityCount  int                `json:"ready_quality_count"`
	TotalQualityCount  int                `json:"total_quality_count"`
	Tasks              []PlayerStatusTask `json:"tasks"`
}

func (h *Handlers) PlayerController(c echo.Context) error {
	// parse & validate request
	type Request struct {
		UUID string `validate:"required,uuid_rfc4122" param:"UUID"`
	}
	var requestValidation Request
	if status, err := helpers.ValidatePath(c, &requestValidation); err != nil {
		return c.Render(status, "error.html", echo.Map{
			"Title": "Player Error",
			"Error": err.Error(),
		})
	}

	requestValidation.UUID = middlewares.PublicVideoID(c)
	dbLink, err := h.loadPlayerLink(c.Param("UUID"))
	if err == nil {
		dbLink.UUID = requestValidation.UUID
	}
	if err != nil {
		return c.Render(http.StatusNotFound, "404.html", echo.Map{})
	}
	if dbLink.File.StorageState == models.FileStorageUnavailable {
		return c.Render(http.StatusServiceUnavailable, "error.html", echo.Map{
			"Title": "Video unavailable",
			"Error": "This video's storage is temporarily detached. Try again after an administrator reconnects it.",
		})
	}

	if !h.playerCaptchaAllowed(c) {
		return c.Redirect(http.StatusSeeOther, "/captcha/challenge?uuid="+dbLink.UUID)
	}

	playerStatus := BuildPlayerStatus(dbLink)
	var jsonQualitys []map[string]string
	var jsonSubtitles []map[string]string
	var jsonAudios []map[string]string
	var jsonWebhooks []map[string]any
	var streamUrl, streamUrlWidth, streamUrlHeight, firstAudio string

	mediaToken, mediaExpiration, err := h.Auth.GenerateMediaToken(h.requestMediaClaims(c, dbLink))
	if err != nil {
		return c.String(http.StatusInternalServerError, "Failed to generate media token")
	}
	c.SetCookie(h.mediaCookie(c, dbLink.UUID, mediaToken, mediaExpiration))

	// List ready HLS qualitys and check if a playable stream exists.
	for _, qualiItem := range dbLink.File.Qualitys {
		if qualiItem.Type == "hls" && qualiItem.Ready {
			jsonQualitys = append(jsonQualitys, map[string]string{
				"url":    fmt.Sprintf("%s/%s/%s/1/stream/video.mp4", h.Config().FolderVideoQualitysPub, dbLink.UUID, qualiItem.Name),
				"label":  qualiItem.Name,
				"height": strconv.Itoa(int(qualiItem.Height)),
				"width":  strconv.Itoa(int(qualiItem.Width)),
			})
			streamUrl = fmt.Sprintf("%s/%s/%s/1/stream/video.mp4", h.Config().FolderVideoQualitysPub, dbLink.UUID, qualiItem.Name)
			streamUrlHeight = strconv.Itoa(int(qualiItem.Height))
			streamUrlWidth = strconv.Itoa(int(qualiItem.Width))
		}
	}

	// List subtitles
	for _, subItem := range dbLink.File.Subtitles {
		if subItem.Ready && h.Deps.Storage != nil && h.Deps.Storage.Layout() != nil {
			key, keyErr := h.Deps.Storage.Layout().Subtitle(dbLink.File.UUID, subItem.UUID, subItem.OutputFile)
			if keyErr == nil {
				if subContent, err := h.readMediaObject(c, dbLink.File.StorageID, key, 16*1024*1024); err == nil {
					jsonSubtitles = append(jsonSubtitles, map[string]string{
						"data": base64.StdEncoding.EncodeToString(subContent),
						"type": subItem.Type,
						"name": subItem.Name,
						"lang": subItem.Lang,
					})
				}
			}
		}
	}

	// List audios
	for _, audioItem := range dbLink.File.Audios {
		if audioItem.Ready {
			jsonAudios = append(jsonAudios, map[string]string{
				"uuid": audioItem.UUID,
				"type": audioItem.Type,
				"name": audioItem.Name,
				"lang": audioItem.Lang,
				"file": audioItem.OutputFile,
			})
			firstAudio = audioItem.UUID
		}
	}

	// List webhooks
	var webhooks []models.Webhook
	if res := h.Deps.DB.
		Where(&models.Webhook{
			UserID: dbLink.UserID,
		}).
		Find(&webhooks); res.Error != nil {
		log.Printf("Failed to query webhooks of file owner: %v", res.Error)
		return c.NoContent(http.StatusInternalServerError)
	}
	for _, webhookItem := range webhooks {
		jsonWebhooks = append(jsonWebhooks, map[string]any{
			"url":      fmt.Sprintf("%s/%s/webhooks/%d", strings.TrimRight(h.Config().FolderVideoQualitysPub, "/"), dbLink.UUID, webhookItem.ID),
			"rpm":      webhookItem.Rpm,
			"reqField": webhookItem.ReqQuery,
			"resField": webhookItem.ResField,
		})
	}

	rawQuality, _ := json.Marshal(jsonQualitys)
	rawSubtitles, _ := json.Marshal(jsonSubtitles)
	rawAudios, _ := json.Marshal(jsonAudios)
	rawWebhooks, _ := json.Marshal(jsonWebhooks)
	rawPlayerStatus, _ := json.Marshal(playerStatus)

	var downloadsEnabled bool
	if h.Config().DownloadEnabled != nil {
		downloadsEnabled = *h.Config().DownloadEnabled
	}

	var continueWatchingPopupEnabled bool
	if h.Config().ContinueWatchingPopupEnabled != nil {
		continueWatchingPopupEnabled = *h.Config().ContinueWatchingPopupEnabled
	}

	playerTemplate := "player_v2.html"
	if h.Config().PlayerV2Enabled != nil && !*h.Config().PlayerV2Enabled {
		playerTemplate = "player.html"
	}

	aspectWidth := dbLink.File.Width
	if aspectWidth <= 0 {
		aspectWidth = 16
	}
	aspectHeight := dbLink.File.Height
	if aspectHeight <= 0 {
		aspectHeight = 9
	}

	return c.Render(http.StatusOK, playerTemplate, echo.Map{
		"Title":                        fmt.Sprintf("%s - %s", h.Config().AppName, dbLink.Name),
		"Description":                  fmt.Sprintf("Watch %s on %s", dbLink.Name, h.Config().AppName),
		"Thumbnail":                    h.playerThumbnail(c, dbLink),
		"StreamUrl":                    template.HTML(streamUrl),
		"StreamUrlWidth":               streamUrlWidth,
		"StreamUrlHeight":              streamUrlHeight,
		"Width":                        dbLink.File.Width,
		"Height":                       dbLink.File.Height,
		"AspectWidth":                  aspectWidth,
		"AspectHeight":                 aspectHeight,
		"Qualitys":                     string(rawQuality),
		"Subtitles":                    string(rawSubtitles),
		"Audios":                       string(rawAudios),
		"AudioUUID":                    firstAudio,
		"Webhooks":                     string(rawWebhooks),
		"StreamIsReady":                playerStatus.Ready,
		"PlayerStatus":                 string(rawPlayerStatus),
		"UUID":                         requestValidation.UUID,
		"PlayerBase":                   playerBaseURL(c, dbLink.UUID),
		"Folder":                       h.Config().FolderVideoQualitysPub,
		"AppName":                      h.Config().AppName,
		"BaseUrl":                      h.Config().BaseUrl,
		"DownloadEnabled":              downloadsEnabled,
		"ContinueWatchingPopupEnabled": continueWatchingPopupEnabled,
	})
}

func (h *Handlers) PlayerStatusController(c echo.Context) error {
	type Request struct {
		UUID string `validate:"required,uuid_rfc4122" param:"UUID"`
	}
	var requestValidation Request
	if status, err := helpers.ValidatePath(c, &requestValidation); err != nil {
		return c.JSON(status, PlayerStatusResponse{
			UUID:    middlewares.PublicVideoID(c),
			Ready:   false,
			State:   PlayerStateNotFound,
			Message: "Video was not found.",
			Tasks:   []PlayerStatusTask{},
		})
	}

	requestValidation.UUID = middlewares.PublicVideoID(c)
	dbLink, err := h.loadPlayerLink(c.Param("UUID"))
	if err == nil {
		dbLink.UUID = requestValidation.UUID
	}
	if err != nil {
		return c.JSON(http.StatusNotFound, PlayerStatusResponse{
			UUID:    requestValidation.UUID,
			Ready:   false,
			State:   PlayerStateNotFound,
			Message: "Video was not found.",
			Tasks:   []PlayerStatusTask{},
		})
	}

	if !h.playerCaptchaAllowed(c) {
		return c.JSON(http.StatusForbidden, PlayerStatusResponse{
			UUID:    dbLink.UUID,
			Ready:   false,
			State:   PlayerStateCaptchaRequired,
			Message: "Captcha verification is required before checking this video.",
			Tasks:   []PlayerStatusTask{},
		})
	}

	return c.JSON(http.StatusOK, BuildPlayerStatus(dbLink))
}

func (h *Handlers) loadPlayerLink(uuid string) (*models.Link, error) {
	var dbLink models.Link
	if res := h.Deps.DB.
		Preload("File").
		Preload("File.Qualitys").
		Preload("File.Subtitles").
		Preload("File.Audios").
		Where(&models.Link{
			UUID: uuid,
		}).
		First(&dbLink); res.Error != nil {
		return nil, res.Error
	}

	return &dbLink, nil
}

func (h *Handlers) playerCaptchaAllowed(c echo.Context) bool {
	if requestFolderShare(c) != nil {
		return true
	}
	if h.Config().CaptchaPlayerEnabled == nil || !*h.Config().CaptchaPlayerEnabled {
		return true
	}

	cookie, err := c.Cookie("captcha_bypass")
	if err != nil {
		return false
	}
	return h.Auth.VerifyCaptchaJWT(cookie.Value, c.RealIP())
}

func BuildPlayerStatus(dbLink *models.Link) PlayerStatusResponse {
	if dbLink != nil && dbLink.File.StorageState == models.FileStorageUnavailable {
		return PlayerStatusResponse{
			UUID:    dbLink.UUID,
			Ready:   false,
			State:   PlayerStateUnavailable,
			Message: "This video's storage is temporarily detached.",
			Tasks:   []PlayerStatusTask{},
		}
	}
	status := PlayerStatusResponse{
		UUID:    dbLink.UUID,
		Ready:   false,
		State:   PlayerStateQueued,
		Message: "Video is queued for encoding.",
		Tasks:   []PlayerStatusTask{},
	}

	var failedQualityCount int
	var waitingQualityCount int
	var activeTask bool

	for _, quality := range dbLink.File.Qualitys {
		if quality.Type != "hls" {
			continue
		}

		taskStatus := playerTaskStatus(quality.Ready, quality.Failed, quality.Encoding, quality.Progress)
		progress := clampProgress(quality.Progress)
		status.Tasks = append(status.Tasks, PlayerStatusTask{
			Type:     "quality",
			Name:     quality.Name,
			Status:   taskStatus,
			Progress: progress,
		})

		status.TotalQualityCount++
		if quality.Ready {
			status.ReadyQualityCount++
			continue
		}
		if quality.Failed {
			failedQualityCount++
			continue
		}

		waitingQualityCount++
		status.PlaybackProgress = maxProgress(status.PlaybackProgress, progress)
		if quality.Encoding || quality.Progress > 0 {
			activeTask = true
			status.ActiveTaskProgress = maxProgress(status.ActiveTaskProgress, progress)
		}
	}

	for _, audio := range dbLink.File.Audios {
		if audio.Ready {
			continue
		}
		progress := clampProgress(audio.Progress)
		status.Tasks = append(status.Tasks, PlayerStatusTask{
			Type:     "audio",
			Name:     audio.Name,
			Status:   playerTaskStatus(audio.Ready, audio.Failed, audio.Encoding, audio.Progress),
			Progress: progress,
		})
		if !audio.Failed && (audio.Encoding || audio.Progress > 0) {
			activeTask = true
			status.ActiveTaskProgress = maxProgress(status.ActiveTaskProgress, progress)
		}
	}

	for _, subtitle := range dbLink.File.Subtitles {
		if subtitle.Ready {
			continue
		}
		progress := clampProgress(subtitle.Progress)
		status.Tasks = append(status.Tasks, PlayerStatusTask{
			Type:     "subtitle",
			Name:     subtitle.Name,
			Status:   playerTaskStatus(subtitle.Ready, subtitle.Failed, subtitle.Encoding, subtitle.Progress),
			Progress: progress,
		})
		if !subtitle.Failed && (subtitle.Encoding || subtitle.Progress > 0) {
			activeTask = true
			status.ActiveTaskProgress = maxProgress(status.ActiveTaskProgress, progress)
		}
	}

	if status.ReadyQualityCount > 0 {
		status.Ready = true
		status.State = PlayerStateReady
		status.Message = "Video is ready to play."
		return status
	}

	if status.TotalQualityCount == 0 || failedQualityCount == status.TotalQualityCount {
		status.State = PlayerStateFailed
		status.Message = "Video encoding failed."
		return status
	}

	if activeTask {
		status.State = PlayerStateEncoding
		status.Message = "Video is still being encoded."
		return status
	}

	if waitingQualityCount > 0 {
		status.State = PlayerStateQueued
		status.Message = "Video is queued for encoding."
		return status
	}

	status.State = PlayerStateFailed
	status.Message = "Video encoding failed."
	return status
}

func playerTaskStatus(ready bool, failed bool, encoding bool, progress float64) string {
	if ready {
		return PlayerStateReady
	}
	if failed {
		return PlayerStateFailed
	}
	if encoding || progress > 0 {
		return PlayerStateEncoding
	}
	return PlayerStateQueued
}

func clampProgress(progress float64) float64 {
	if math.IsNaN(progress) || math.IsInf(progress, 0) || progress < 0 {
		return 0
	}
	if progress <= 1 {
		progress *= 100
	}
	if progress > 100 {
		return 100
	}
	return progress
}

func maxProgress(current float64, next float64) float64 {
	if next > current {
		return next
	}
	return current
}

func buildMediaClaims(dbLink *models.Link) auth.MediaClaims {
	qualityIDs := map[string]uint{}
	audioIDs := map[string]uint{}
	subtitleUUIDs := []string{}

	for _, quality := range dbLink.File.Qualitys {
		if quality.Ready {
			qualityIDs[quality.Name] = quality.ID
		}
	}
	for _, audio := range dbLink.File.Audios {
		if audio.Ready {
			audioIDs[audio.UUID] = audio.ID
		}
	}
	for _, subtitle := range dbLink.File.Subtitles {
		if subtitle.Ready {
			subtitleUUIDs = append(subtitleUUIDs, subtitle.UUID)
		}
	}

	return auth.MediaClaims{
		LinkUUID:      dbLink.UUID,
		FileUUID:      dbLink.File.UUID,
		StorageID:     dbLink.File.StorageID,
		StoragePoolID: valueOrZero(dbLink.File.StoragePoolID),
		UserID:        dbLink.UserID,
		FileID:        dbLink.FileID,
		QualityIDs:    qualityIDs,
		AudioIDs:      audioIDs,
		SubtitleUUIDs: subtitleUUIDs,
	}
}

func valueOrZero(value *uint) uint {
	if value == nil {
		return 0
	}
	return *value
}

func (h *Handlers) mediaCookie(c echo.Context, linkUUID string, token string, expiration time.Time) *http.Cookie {
	secure := h.requestIsHTTPS(c)
	sameSite := http.SameSiteLaxMode
	if secure {
		sameSite = http.SameSiteNoneMode
	}

	return &http.Cookie{
		Name:     auth.MediaCookieName,
		Value:    token,
		Path:     h.mediaCookiePath(linkUUID),
		Expires:  expiration,
		MaxAge:   int(auth.MediaTokenDuration.Seconds()),
		HttpOnly: true,
		Secure:   secure,
		SameSite: sameSite,
	}
}

func (h *Handlers) mediaCookiePath(linkUUID string) string {
	return strings.TrimRight(h.Config().FolderVideoQualitysPub, "/") + "/" + linkUUID
}

func (h *Handlers) requestIsHTTPS(c echo.Context) bool {
	if strings.HasPrefix(strings.ToLower(h.Config().BaseUrl), "https://") {
		return true
	}
	req := c.Request()
	if req.TLS != nil {
		return true
	}
	return middlewares.IsTrustedProxyHTTPS(c)
}
