package controllers

import (
	"ch/kirari04/videocms/app"
	"ch/kirari04/videocms/configdb"
	"ch/kirari04/videocms/helpers"
	"ch/kirari04/videocms/models"
	"context"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/labstack/echo/v4"
	"gorm.io/gorm"
)

func (h *Handlers) UpdateSettings(c echo.Context) error {
	h.settingsMu.Lock()
	defer h.settingsMu.Unlock()

	// Merge write-only secrets before validating the complete configuration.
	var validation models.SettingValidation
	if err := c.Bind(&validation); err != nil || validation.ID == 0 {
		return c.String(http.StatusBadRequest, "malformated request")
	}

	var previousSetting models.Setting
	if res := h.Deps.DB.First(&previousSetting, validation.ID); res.Error != nil {
		return c.String(http.StatusBadRequest, "Setting not found by id")
	}
	validation.JwtSecretKey = previousSetting.JwtSecretKey
	validation.JwtMediaSecretKey = previousSetting.JwtMediaSecretKey
	if validation.Captcha_Recaptcha_PrivateKey == "" {
		validation.Captcha_Recaptcha_PrivateKey = previousSetting.Captcha_Recaptcha_PrivateKey
	}
	if validation.Captcha_Hcaptcha_PrivateKey == "" {
		validation.Captcha_Hcaptcha_PrivateKey = previousSetting.Captcha_Hcaptcha_PrivateKey
	}
	if validation.Captcha_Turnstile_PrivateKey == "" {
		validation.Captcha_Turnstile_PrivateKey = previousSetting.Captcha_Turnstile_PrivateKey
	}
	if errors := helpers.ValidateStruct(&validation); len(errors) > 0 {
		return c.String(http.StatusBadRequest, fmt.Sprintf("%s [%s] : %s", errors[0].FailedField, errors[0].Tag, errors[0].Value))
	}
	remoteDownloadsWereEnabled := settingFlagEnabled(previousSetting.RemoteDownloadEnabled, true)
	remoteDownloadsNowDisabled := !settingFlagEnabled(validation.RemoteDownloadEnabled, true)
	downloadsWereEnabled := settingFlagEnabled(previousSetting.DownloadEnabled, true)
	downloadsNowDisabled := !settingFlagEnabled(validation.DownloadEnabled, true)
	encodingsWereEnabled := settingFlagEnabled(previousSetting.EncodingEnabled, true)
	encodingsNowDisabled := !settingFlagEnabled(validation.EncodingEnabled, true)
	encoderConfigChanged := settingFlagEnabled(previousSetting.EncodingEnabled, true) != settingFlagEnabled(validation.EncodingEnabled, true) ||
		strings.TrimSpace(previousSetting.MaxRunningEncodes) != strings.TrimSpace(validation.MaxRunningEncodes)

	var setting models.Setting
	setting.ID = validation.ID
	setting.SecurityVersion = previousSetting.SecurityVersion
	setting.LegacyPGS = previousSetting.LegacyPGS && validation.PluginPgsServer == previousSetting.PluginPgsServer
	setting.AppName = validation.AppName
	setting.BaseUrl = validation.BaseUrl
	setting.ProjectExampleVideo = validation.ProjectExampleVideo
	setting.JwtSecretKey = validation.JwtSecretKey
	setting.JwtMediaSecretKey = validation.JwtMediaSecretKey
	setting.ReloadHtml = validation.ReloadHtml
	setting.EncodingEnabled = validation.EncodingEnabled
	setting.UploadEnabled = validation.UploadEnabled
	setting.RatelimitEnabled = validation.RatelimitEnabled
	setting.RatelimitRateGlobal = validation.RatelimitRateGlobal
	setting.RatelimitBurstGlobal = validation.RatelimitBurstGlobal
	setting.RatelimitRateAuth = validation.RatelimitRateAuth
	setting.RatelimitBurstAuth = validation.RatelimitBurstAuth
	setting.RatelimitRateApi = validation.RatelimitRateApi
	setting.RatelimitBurstApi = validation.RatelimitBurstApi
	setting.RatelimitRateUpload = validation.RatelimitRateUpload
	setting.RatelimitBurstUpload = validation.RatelimitBurstUpload
	setting.RatelimitRateWeb = validation.RatelimitRateWeb
	setting.RatelimitBurstWeb = validation.RatelimitBurstWeb
	setting.CloudflareEnabled = validation.CloudflareEnabled
	setting.BunnyCDNEnabled = validation.BunnyCDNEnabled
	setting.FastlyEnabled = validation.FastlyEnabled
	setting.KeyCDNEnabled = validation.KeyCDNEnabled
	setting.TrustedProxies = validation.TrustedProxies
	setting.TrustLocalTraffic = validation.TrustLocalTraffic
	setting.MaxItemsMultiDelete = validation.MaxItemsMultiDelete
	setting.MaxRunningEncodes = validation.MaxRunningEncodes
	setting.MaxParallelFFmpegTasks = validation.MaxParallelFFmpegTasks
	setting.MaxFramerate = validation.MaxFramerate
	setting.MaxUploadFilesize = validation.MaxUploadFilesize
	setting.MaxUploadChunkSize = validation.MaxUploadChunkSize
	setting.MaxUploadSessions = validation.MaxUploadSessions
	setting.MaxPostSize = validation.MaxPostSize
	setting.CorsAllowHeaders = validation.CorsAllowHeaders
	setting.CorsAllowOrigins = validation.CorsAllowOrigins
	setting.CorsAllowCredentials = validation.CorsAllowCredentials
	setting.CaptchaEnabled = validation.CaptchaEnabled
	setting.CaptchaLoginEnabled = validation.CaptchaLoginEnabled
	setting.CaptchaPlayerEnabled = validation.CaptchaPlayerEnabled
	setting.CaptchaType = validation.CaptchaType
	setting.Captcha_Recaptcha_PrivateKey = validation.Captcha_Recaptcha_PrivateKey
	setting.Captcha_Recaptcha_PublicKey = validation.Captcha_Recaptcha_PublicKey
	setting.Captcha_Hcaptcha_PrivateKey = validation.Captcha_Hcaptcha_PrivateKey
	setting.Captcha_Hcaptcha_PublicKey = validation.Captcha_Hcaptcha_PublicKey
	setting.Captcha_Turnstile_PrivateKey = validation.Captcha_Turnstile_PrivateKey
	setting.Captcha_Turnstile_PublicKey = validation.Captcha_Turnstile_PublicKey
	setting.EncodeHls240p = validation.EncodeHls240p
	setting.Hls240pVideoBitrate = validation.Hls240pVideoBitrate
	setting.Hls240pCrf = validation.Hls240pCrf
	setting.EncodeHls360p = validation.EncodeHls360p
	setting.Hls360pVideoBitrate = validation.Hls360pVideoBitrate
	setting.Hls360pCrf = validation.Hls360pCrf
	setting.EncodeHls480p = validation.EncodeHls480p
	setting.Hls480pVideoBitrate = validation.Hls480pVideoBitrate
	setting.Hls480pCrf = validation.Hls480pCrf
	setting.EncodeHls720p = validation.EncodeHls720p
	setting.Hls720pVideoBitrate = validation.Hls720pVideoBitrate
	setting.Hls720pCrf = validation.Hls720pCrf
	setting.EncodeHls1080p = validation.EncodeHls1080p
	setting.Hls1080pVideoBitrate = validation.Hls1080pVideoBitrate
	setting.Hls1080pCrf = validation.Hls1080pCrf
	setting.EncodeHls1440p = validation.EncodeHls1440p
	setting.Hls1440pVideoBitrate = validation.Hls1440pVideoBitrate
	setting.Hls1440pCrf = validation.Hls1440pCrf
	setting.EncodeHls2160p = validation.EncodeHls2160p
	setting.Hls2160pVideoBitrate = validation.Hls2160pVideoBitrate
	setting.Hls2160pCrf = validation.Hls2160pCrf
	setting.PluginPgsServer = validation.PluginPgsServer
	setting.EnablePluginPgsServer = validation.EnablePluginPgsServer
	setting.DownloadEnabled = validation.DownloadEnabled
	setting.RemoteDownloadEnabled = validation.RemoteDownloadEnabled
	setting.ContinueWatchingPopupEnabled = validation.ContinueWatchingPopupEnabled
	setting.PlayerV2Enabled = validation.PlayerV2Enabled
	setting.MaxParallelDownloads = validation.MaxParallelDownloads
	setting.RemoteDownloadTimeout = validation.RemoteDownloadTimeout
	setting.MaxParallelDownloadPreparations = validation.MaxParallelDownloadPreparations
	setting.MaxQueuedDownloadPreparations = validation.MaxQueuedDownloadPreparations
	setting.DownloadPreparationRetentionHours = validation.DownloadPreparationRetentionHours

	var snapshot app.Snapshot
	err := h.Deps.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Save(&setting).Error; err != nil {
			return err
		}
		var err error
		snapshot, err = configdb.LoadSnapshot(tx, h.Config())
		return err
	})
	if err != nil {
		log.Println("Failed to reload settings", err)
		return c.NoContent(http.StatusInternalServerError)
	}
	h.Deps.Snapshots.Replace(snapshot)
	if h.Workers != nil && encoderConfigChanged {
		h.Workers.NotifyEncoderConfigChanged()
	}
	if h.Deps.Background != nil {
		h.Deps.Background.Wake()
		actorID, _ := c.Get("UserID").(uint)
		actorName, _ := c.Get("Username").(string)
		if encodingsWereEnabled && encodingsNowDisabled {
			_ = h.Deps.Background.CancelKinds(context.Background(), []string{"media.encode."}, actorID, actorName, "Encoding disabled by administrator")
		}
		if remoteDownloadsWereEnabled && remoteDownloadsNowDisabled {
			_ = h.Deps.Background.CancelKinds(context.Background(), []string{"remote.fetch"}, actorID, actorName, "Remote downloads disabled by administrator")
		}
		if downloadsWereEnabled && downloadsNowDisabled {
			_ = h.Deps.Background.CancelKinds(context.Background(), []string{"download.prepare"}, actorID, actorName, "Prepared downloads disabled by administrator")
		}
	}
	c.Response().Header().Set("X-VideoCMS-Restart-Required", "cors, proxies, body limits, rate limits")
	return c.String(http.StatusOK, "ok")
}

func settingFlagEnabled(value string, fallback bool) bool {
	if enabled, err := strconv.ParseBool(strings.TrimSpace(value)); err == nil {
		return enabled
	}
	return fallback
}
