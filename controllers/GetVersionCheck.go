package controllers

import (
	"ch/kirari04/videocms/config"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"
	"io"
	"time"
)

type githubLatestRelease struct {
	TagName string `json:"tag_name"`
}

func (h *Handlers) GetVersionCheck(c echo.Context) error {

	req, err := http.NewRequestWithContext(c.Request().Context(), http.MethodGet, "https://api.github.com/repos/Kirari04/videocms/releases/latest", nil)
	if err != nil {
		return c.NoContent(http.StatusInternalServerError)
	}
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return c.String(http.StatusBadGateway, "Version check unavailable")
	}
	defer res.Body.Close()
	var latestRelease githubLatestRelease
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&latestRelease) != nil {
		return c.String(http.StatusBadGateway, "Invalid release response")
	}
	newestVersion := strings.TrimSpace(latestRelease.TagName)
	currentVersion := strings.TrimSpace(config.VERSION)

	if newestVersion == "" {
		return c.String(http.StatusInternalServerError, "Error fetching version: latest release tag is empty")
	}

	if currentVersion != newestVersion {
		return c.String(http.StatusBadRequest, fmt.Sprintf("A new version is available: %s. Current version: %s", newestVersion, currentVersion))
	}

	return c.String(http.StatusOK, fmt.Sprintf("You are using the latest version: %s", currentVersion))
}
