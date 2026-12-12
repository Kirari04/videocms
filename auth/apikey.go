package auth

import (
	"ch/kirari04/videocms/models"
	"crypto/subtle"
	"errors"
	"strings"
	"time"
)

func (s *Service) VerifyApiKey(key string) (*models.ApiKey, error) {
	if s == nil || s.Deps == nil || s.Deps.DB == nil {
		return nil, errors.New("database dependency is nil")
	}

	if !strings.HasPrefix(key, "ak_") {
		return nil, errors.New("invalid api key")
	}
	digest := models.ApiKeyDigest(key)
	var apiKey models.ApiKey
	if err := s.Deps.DB.Preload("User").Where("`key` = ?", digest).First(&apiKey).Error; err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare([]byte(apiKey.Key), []byte(digest)) != 1 {
		return nil, errors.New("invalid api key")
	}
	if apiKey.User.ID == 0 || apiKey.User.ID != apiKey.UserID {
		return nil, errors.New("api key owner not found")
	}

	if apiKey.ExpiresAt != nil && time.Now().After(*apiKey.ExpiresAt) {
		return nil, errors.New("api key expired")
	}

	return &apiKey, nil
}
