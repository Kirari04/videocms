package controllers

import (
	"ch/kirari04/videocms/helpers"
	"ch/kirari04/videocms/models"
	"net/http"

	"github.com/labstack/echo/v4"
)

func (h *Handlers) CreateFile(c echo.Context) error {
	if !*h.Config().UploadEnabled {
		return c.String(http.StatusServiceUnavailable, "Upload has been desabled")
	}

	// parse & validate request
	var fileValidation models.FileCreateValidation
	if status, err := helpers.Validate(c, &fileValidation); err != nil {
		return c.String(status, err.Error())
	}

	file, err := c.FormFile("file")
	if err != nil {
		return c.String(http.StatusBadRequest, "No File uploaded")
	}
	src, err := file.Open()
	if err != nil {
		c.Logger().Error("Failed to open src file", err)
		return c.NoContent(http.StatusInternalServerError)
	}
	defer src.Close()

	status, link, err := h.Logic.SimpleUpload(fileValidation.ParentFolderID, file.Filename, src, file.Size, c.Get("UserID").(uint))
	if err != nil {
		return c.String(status, err.Error())
	}
	return c.JSON(status, link)
}
