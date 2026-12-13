package configdb

import (
	"log"
	"net/url"
	"reflect"
	"strconv"
	"strings"

	"ch/kirari04/videocms/models"
	"github.com/go-playground/validator/v10"
)

// The previous validator checked string lengths for numeric fields. Repair
// only newly constrained values, once, in the snapshot save transaction.
// Empty fields receive the same defaults as new installations.
func upgradeSettings(s *models.Setting, v *validator.Validate) {
	if s.MaxUploadChunkSize == "" {
		s.MaxUploadChunkSize = s.LegacyMaxUploadChunkSize
	}
	enabled, _ := strconv.ParseBool(s.EnablePluginPgsServer)
	s.LegacyPGS = enabled && s.PluginPgsServer != ""
	errs, _ := v.Struct(s).(validator.ValidationErrors)
	for _, e := range errs {
		switch e.Tag() {
		case "integer":
			// Use the bounds from the API schema, including the per-field
			// upper limits. Never pass an unbounded legacy value to workers.
			field := reflect.ValueOf(s).Elem().FieldByName(e.StructField())
			bounds := strings.Fields(e.Param())
			minimum, _ := strconv.ParseInt(bounds[0], 10, 64)
			maximum, _ := strconv.ParseInt(bounds[1], 10, 64)
			n, err := strconv.ParseInt(field.String(), 10, 64)
			if err != nil || n < minimum {
				field.SetString("")
			} else {
				field.SetString(strconv.FormatInt(min(n, maximum), 10))
			}
		case "bitrate":
			reflect.ValueOf(s).Elem().FieldByName(e.StructField()).SetString("")
		case "http_url", "max":
			switch e.StructField() {
			case "BaseUrl":
				s.BaseUrl = ""
			case "PluginPgsServer":
				s.PluginPgsServer = ""
				s.EnablePluginPgsServer = "false"
				s.LegacyPGS = false
			default:
				continue
			}
		case "oneof", "required":
			if e.StructField() != "CaptchaType" {
				continue
			}
			if on, _ := strconv.ParseBool(s.CaptchaEnabled); on {
				// Preserve the old fail-closed behavior on protected routes
				// without preventing unrelated requests or admin corrections.
				s.LegacyCaptchaInvalid = true
			} else {
				s.CaptchaType = ""
			}
		default:
			continue
		}
		log.Printf("Upgrading legacy setting %s", e.StructField())
	}
	if s.LegacyPGS {
		u, err := url.Parse(s.PluginPgsServer)
		s.LegacyPGS = err == nil && u.User == nil && u.Hostname() != ""
	}
}

func onlyCaptchaTypeInvalid(err error) bool {
	fields, ok := err.(validator.ValidationErrors)
	return ok && len(fields) == 1 && fields[0].StructField() == "CaptchaType"
}
