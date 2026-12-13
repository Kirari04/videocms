package models

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
)

type UserSettings struct {
	WebhooksEnabled       bool
	WebhooksMax           int
	UploadSessionsMax     int64
	MaxRemoteDownloads    int
	RemoteDownloadEnabled *bool
}

const DefaultMaxRemoteDownloads = 5

func (j UserSettings) EffectiveRemoteDownloadEnabled() bool {
	if j.RemoteDownloadEnabled == nil {
		return true
	}
	return *j.RemoteDownloadEnabled
}

func (j UserSettings) EffectiveMaxRemoteDownloads() int {
	if j.MaxRemoteDownloads <= 0 {
		return DefaultMaxRemoteDownloads
	}
	return j.MaxRemoteDownloads
}

// Scan scan value into Jsonb, implements sql.Scanner interface
func (j *UserSettings) Scan(value interface{}) error {
	bytes, ok := value.([]byte)
	if !ok {
		return errors.New(fmt.Sprint("Failed to unmarshal JSONB value:", value))
	}

	result := UserSettings{}
	err := json.Unmarshal(bytes, &result)
	*j = UserSettings(result)
	return err
}

// Value return json value, implement driver.Valuer interface
func (j UserSettings) Value() (driver.Value, error) {
	v, err := json.Marshal(j)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(v).MarshalJSON()
}

type UserSettingsUpdateValidation struct {
	CurrentPassword    string  `validate:"omitempty,bcryptlen"`
	NewPassword        *string `validate:"omitempty,min=8,bcryptlen"`
	MaxRemoteDownloads *int    `validate:"omitempty,min=0"`
}

func UploadLimitReached(active, global, personal int64) bool {
	return global > 0 && active >= global || personal > 0 && active >= personal
}
