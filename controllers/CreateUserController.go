package controllers

import (
	"ch/kirari04/videocms/helpers"
	"net/http"

	"github.com/labstack/echo/v4"
)

type CreateUserRequest struct {
	Username              string  `json:"username" validate:"required,min=3,max=32"`
	Password              string  `json:"password" validate:"required,min=8,bcryptlen"`
	Email                 string  `json:"email" validate:"omitempty,email"`
	Admin                 bool    `json:"admin"`
	Storage               int64   `json:"storage"`
	Balance               float64 `json:"balance"`
	MaxRemoteDownloads    *int    `json:"maxRemoteDownloads" validate:"omitempty,min=1"`
	RemoteDownloadEnabled *bool   `json:"remoteDownloadEnabled" validate:"omitempty,boolean"`
	StoragePoolID         *uint   `json:"storagePoolId"`
}

func (h *Handlers) CreateUser(c echo.Context) error {
	req := new(CreateUserRequest)
	if status, err := helpers.Validate(c, req); err != nil {
		return c.String(status, err.Error())
	}

	status, user, err := h.Logic.CreateUser(req.Username, req.Password, req.Email, req.Admin, req.Storage, req.Balance, req.MaxRemoteDownloads, req.RemoteDownloadEnabled, req.StoragePoolID)
	if err != nil {
		return c.String(status, err.Error())
	}

	return c.JSON(http.StatusCreated, user)
}
