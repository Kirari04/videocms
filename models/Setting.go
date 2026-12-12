package models

import (
	"github.com/go-playground/validator/v10"
	"regexp"
	"strconv"
	"strings"
)

var bitratePattern = regexp.MustCompile(`^[1-9][0-9]{0,6}[kKmM]?$`)

func ValidBitrate(value string) bool { return len(value) <= 7 && bitratePattern.MatchString(value) }

// HTTP updates and persisted settings use the same numeric bounds. The
// underlying string fields are retained for existing databases and clients.
func RegisterValidation(v *validator.Validate) {
	v.RegisterValidation("bitrate", func(fl validator.FieldLevel) bool { return ValidBitrate(fl.Field().String()) })
	v.RegisterValidation("bcryptlen", func(fl validator.FieldLevel) bool { return len(fl.Field().String()) <= 72 })
	v.RegisterValidation("integer", func(fl validator.FieldLevel) bool {
		bounds := strings.Fields(fl.Param())
		n, err := strconv.ParseInt(fl.Field().String(), 10, 64)
		lower, _ := strconv.ParseInt(bounds[0], 10, 64)
		upper, _ := strconv.ParseInt(bounds[1], 10, 64)
		return err == nil && n >= lower && n <= upper
	})
	v.RegisterStructValidation(func(sl validator.StructLevel) {
		setting := sl.Current().Interface().(Setting)
		if enabled, _ := strconv.ParseBool(setting.CaptchaEnabled); enabled && setting.CaptchaType == "" {
			sl.ReportError(setting.CaptchaType, "CaptchaType", "CaptchaType", "required", "")
		}
	}, Setting{})
}

type SettingValidation struct {
	ID uint `validate:"required,number"`
	Setting
}

type Setting struct {
	Model
	// Internal migration state. Never accepted through the settings API.
	SecurityVersion      uint `json:"-"`
	LegacyPGS            bool `json:"-"`
	LegacyCaptchaInvalid bool `json:"-"`

	AppName string `validate:"required,min=1,max=120" gorm:"size:120;"`
	BaseUrl string `validate:"required,http_url,max=120" gorm:"size:120;"`

	ProjectExampleVideo string `validate:"required,min=1,max=512" gorm:"size:512;"`

	JwtSecretKey      string `json:"-" validate:"required,min=8,max=512" gorm:"size:512;"`
	JwtMediaSecretKey string `json:"-" validate:"required,min=8,max=512" gorm:"size:512;"`

	ReloadHtml       string `validate:"required,boolean"`
	EncodingEnabled  string `validate:"required,boolean"`
	UploadEnabled    string `validate:"required,boolean"`
	RatelimitEnabled string `validate:"required,boolean"`

	RatelimitRateGlobal  string `validate:"required,integer=0 1000000"`
	RatelimitBurstGlobal string `validate:"required,integer=0 1000000"`
	RatelimitRateAuth    string `validate:"required,integer=0 1000000"`
	RatelimitBurstAuth   string `validate:"required,integer=0 1000000"`
	RatelimitRateApi     string `validate:"required,integer=0 1000000"`
	RatelimitBurstApi    string `validate:"required,integer=0 1000000"`
	RatelimitRateUpload  string `validate:"required,integer=0 1000000"`
	RatelimitBurstUpload string `validate:"required,integer=0 1000000"`
	RatelimitRateWeb     string `validate:"required,integer=0 1000000"`
	RatelimitBurstWeb    string `validate:"required,integer=0 1000000"`

	CloudflareEnabled string `validate:"required,boolean"`
	BunnyCDNEnabled   string `validate:"required,boolean"`
	FastlyEnabled     string `validate:"required,boolean"`
	KeyCDNEnabled     string `validate:"required,boolean"`
	TrustedProxies    string `validate:"max=2000" gorm:"size:2000;"`
	TrustLocalTraffic string `validate:"required,boolean"`

	MaxItemsMultiDelete    string `validate:"required,integer=1 1000000"`
	MaxRunningEncodes      string `validate:"required,integer=1 64"`
	MaxParallelFFmpegTasks string `validate:"required,integer=1 16"`
	MaxFramerate           string `validate:"required,integer=1 1000"`

	MaxUploadFilesize        string `validate:"required,integer=1 1125899906842624"`
	MaxUploadChunkSize       string `validate:"required,integer=1 1099511627776"`
	LegacyMaxUploadChunkSize string `json:"-" gorm:"column:max_upload_chuncksize"`
	MaxUploadSessions        string `validate:"required,integer=1 1000000"`
	MaxPostSize              string `validate:"required,integer=1 1099511627776"`

	CorsAllowOrigins     string `validate:"required,min=1,max=1000" gorm:"size:1000;"`
	CorsAllowHeaders     string `validate:"required,min=1,max=1000" gorm:"size:1000;"`
	CorsAllowCredentials string `validate:"required,boolean"`

	CaptchaEnabled               string `validate:"required,boolean"`
	CaptchaLoginEnabled          string `validate:"required,boolean"`
	CaptchaPlayerEnabled         string `validate:"required,boolean"`
	CaptchaType                  string `validate:"omitempty,oneof=recaptcha hcaptcha turnstile" gorm:"size:10;"`
	Captcha_Recaptcha_PrivateKey string `validate:"required_if=CaptchaType recaptcha,omitempty,min=1,max=40" gorm:"size:40;"`
	Captcha_Recaptcha_PublicKey  string `validate:"required_if=CaptchaType recaptcha,omitempty,min=1,max=40" gorm:"size:40;"`
	Captcha_Hcaptcha_PrivateKey  string `validate:"required_if=CaptchaType hcaptcha,omitempty,min=1,max=42" gorm:"size:42;"`
	Captcha_Hcaptcha_PublicKey   string `validate:"required_if=CaptchaType hcaptcha,omitempty,uuid_rfc4122"`
	Captcha_Turnstile_PrivateKey string `validate:"required_if=CaptchaType turnstile,omitempty,min=1,max=100" gorm:"size:100;"`
	Captcha_Turnstile_PublicKey  string `validate:"required_if=CaptchaType turnstile,omitempty,min=1,max=100" gorm:"size:100;"`

	EncodeHls240p        string `validate:"required,boolean"`
	Hls240pVideoBitrate  string `validate:"required,bitrate" gorm:"size:7;"`
	Hls240pCrf           string `validate:"required,integer=0 51" gorm:"size:2;"`
	EncodeHls360p        string `validate:"required,boolean"`
	Hls360pVideoBitrate  string `validate:"required,bitrate" gorm:"size:7;"`
	Hls360pCrf           string `validate:"required,integer=0 51" gorm:"size:2;"`
	EncodeHls480p        string `validate:"required,boolean"`
	Hls480pVideoBitrate  string `validate:"required,bitrate" gorm:"size:7;"`
	Hls480pCrf           string `validate:"required,integer=0 51" gorm:"size:2;"`
	EncodeHls720p        string `validate:"required,boolean"`
	Hls720pVideoBitrate  string `validate:"required,bitrate" gorm:"size:7;"`
	Hls720pCrf           string `validate:"required,integer=0 51" gorm:"size:2;"`
	EncodeHls1080p       string `validate:"required,boolean"`
	Hls1080pVideoBitrate string `validate:"required,bitrate" gorm:"size:7;"`
	Hls1080pCrf          string `validate:"required,integer=0 51" gorm:"size:2;"`
	EncodeHls1440p       string `validate:"required,boolean"`
	Hls1440pVideoBitrate string `validate:"required,bitrate" gorm:"size:7;"`
	Hls1440pCrf          string `validate:"required,integer=0 51" gorm:"size:2;"`
	EncodeHls2160p       string `validate:"required,boolean"`
	Hls2160pVideoBitrate string `validate:"required,bitrate" gorm:"size:7;"`
	Hls2160pCrf          string `validate:"required,integer=0 51" gorm:"size:2;"`

	PluginPgsServer       string `validate:"required,http_url,max=2048"`
	EnablePluginPgsServer string `validate:"required,boolean"`

	DownloadEnabled              string `validate:"required,boolean"`
	RemoteDownloadEnabled        string `validate:"required,boolean"`
	ContinueWatchingPopupEnabled string `validate:"required,boolean"`
	PlayerV2Enabled              string `validate:"required,boolean"`

	MaxParallelDownloads  string `validate:"required,integer=1 64"`
	RemoteDownloadTimeout string `validate:"required,integer=1 604800"`

	MaxParallelDownloadPreparations   string `validate:"required,integer=1 8"`
	MaxQueuedDownloadPreparations     string `validate:"required,integer=1 500"`
	DownloadPreparationRetentionHours string `validate:"required,integer=1 168"`
}
