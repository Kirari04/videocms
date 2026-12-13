package controllers

import (
	"ch/kirari04/videocms/auth"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"
)

func (h *Handlers) AuthRefresh(c echo.Context) error {
	bearer := auth.Authorization(c.Request())
	if bearer == "" {
		return c.NoContent(http.StatusForbidden)
	}
	bearerHeader := strings.Split(bearer, " ")
	tokenString := bearerHeader[len(bearerHeader)-1]

	if strings.HasPrefix(tokenString, "ak_") {
		return c.String(http.StatusForbidden, "API Keys cannot be refreshed")
	}

	newTokenString, expirationTime, err := h.Auth.RefreshJWT(tokenString)
	if err != nil {
		return c.String(http.StatusForbidden, err.Error())
	}

	c.Response().Header().Set("Cache-Control", "no-store")
	if strings.HasPrefix(c.Request().Header.Get("Authorization"), "Bearer csrf_") {
		newTokenString = h.setBrowserSession(c, newTokenString, expirationTime)
	}
	return c.JSON(http.StatusOK, echo.Map{
		"exp":   expirationTime,
		"token": newTokenString,
	})
}
