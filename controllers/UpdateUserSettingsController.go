package controllers

import (
	"ch/kirari04/videocms/helpers"
	"ch/kirari04/videocms/models"
	"log"
	"net/http"

	"github.com/labstack/echo/v4"
	"gorm.io/gorm"
)

func (h *Handlers) UpdateUserSettingsController(c echo.Context) error {
	// parse & validate request
	var validater models.UserSettingsUpdateValidation
	if status, err := helpers.Validate(c, &validater); err != nil {
		return c.String(status, err.Error())
	}

	userId, ok := c.Get("UserID").(uint)
	if !ok {
		log.Println("Failed to catch userID")
		return c.NoContent(http.StatusInternalServerError)
	}

	isApiKey, _ := c.Get("IsApiKey").(bool)
	if isApiKey {
		return c.String(http.StatusForbidden, "API Key Not Permitted to Update Settings")
	}

	var user models.User
	if res := h.Deps.DB.First(&user, userId); res.Error != nil {
		log.Println("Failed to catch userID on db")
		return c.NoContent(http.StatusInternalServerError)
	}

	// if new password is set, update it
	if validater.NewPassword != nil {
		if !helpers.CheckPasswordHash(validater.CurrentPassword, user.Hash) {
			return c.String(http.StatusForbidden, "Incorrect current password")
		}
		// hash the new password
		rawhash, err := helpers.HashPassword(*validater.NewPassword)
		if err != nil {
			log.Println("Failed to hash new password", err)
			return c.NoContent(http.StatusInternalServerError)
		}
		res := h.Deps.DB.Model(&models.User{}).Where("id = ? AND hash = ?", userId, user.Hash).Updates(map[string]any{
			"hash": rawhash, "session_version": gorm.Expr("COALESCE(session_version, 0) + 1"),
		})
		if res.Error == nil && res.RowsAffected == 0 {
			return c.NoContent(http.StatusConflict)
		}
		if res.Error != nil {
			log.Println("Failed to update user password", res.Error)
			return c.NoContent(http.StatusInternalServerError)
		}
	}

	return c.NoContent(http.StatusOK)
}
