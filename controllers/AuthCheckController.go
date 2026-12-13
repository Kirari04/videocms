package controllers

import (
	"ch/kirari04/videocms/auth"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"
)

func (h *Handlers) AuthCheck(c echo.Context) error {
	bearer := auth.Authorization(c.Request())
	if bearer == "" {
		return c.NoContent(http.StatusForbidden)
	}
	bearerHeader := strings.Split(bearer, " ")
	tokenString := bearerHeader[len(bearerHeader)-1]

	if strings.HasPrefix(tokenString, "ak_") {
		apiKey, err := h.Auth.VerifyApiKey(tokenString)
		if err != nil {
			return c.NoContent(http.StatusForbidden)
		}

		return c.JSON(http.StatusOK, echo.Map{
			"username":   apiKey.User.Username,
			"is_api_key": true,
			"exp":        apiKey.ExpiresAt,
		})
	}

	token, claims, err := h.Auth.VerifyJWT(tokenString)
	if err != nil {
		return c.NoContent(http.StatusForbidden)
	}
	if !token.Valid {
		return c.NoContent(http.StatusForbidden)
	}
	response := echo.Map{"username": claims.Username, "exp": claims.ExpiresAt.Time}
	// Convert the previous web client's bearer token without renewing its
	// lifetime or bypassing the normal session revocation checks.
	if c.Request().Header.Get("X-VideoCMS-Session") == "cookie" {
		if !auth.BrowserRequestAllowed(c.Request()) {
			return c.NoContent(http.StatusForbidden)
		}
		c.Response().Header().Set("Cache-Control", "no-store")
		response["token"] = h.setBrowserSession(c, tokenString, claims.ExpiresAt.Time)
	}
	return c.JSON(http.StatusOK, response)
}
