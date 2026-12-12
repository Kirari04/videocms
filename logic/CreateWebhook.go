package logic

import (
	"ch/kirari04/videocms/models"
	"errors"
	"gorm.io/gorm"
	"net/http"

	"github.com/labstack/echo/v4"
)

func (s *Service) CreateWebhook(webhookValidation *models.WebhookCreateValidation, userID uint) (status int, response string, err error) {
	status = http.StatusInternalServerError
	err = s.Deps.DB.Transaction(func(tx *gorm.DB) error {
		var user models.User
		if err := tx.First(&user, userID).Error; err != nil {
			return err
		}
		var count int64
		if err := tx.Model(&models.Webhook{}).Where("user_id = ?", userID).Count(&count).Error; err != nil {
			return err
		}
		if !user.Settings.WebhooksEnabled || count >= int64(user.Settings.WebhooksMax) {
			status = http.StatusForbidden
			return errors.New("webhooks disabled or quota reached")
		}
		return tx.Create(&models.Webhook{
			Name:     webhookValidation.Name,
			Url:      webhookValidation.Url,
			Rpm:      webhookValidation.Rpm,
			ReqQuery: webhookValidation.ReqQuery,
			ResField: webhookValidation.ResField,
			UserID:   userID,
		}).Error
	})
	if err != nil {
		if status == http.StatusForbidden {
			return status, "", err
		}
		return http.StatusInternalServerError, "", echo.ErrInternalServerError
	}
	return http.StatusOK, "ok", nil
}
