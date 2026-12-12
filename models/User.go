package models

type User struct {
	Model
	Username       string `gorm:"unique;size:32;"`
	Hash           string `gorm:"size:250;" json:"-"`
	SessionVersion uint64 `gorm:"not null;default:0" json:"-"`
	Admin          bool
	Email          string
	Balance        float64
	Storage        int64
	Settings       UserSettings
	StoragePoolID  *uint
	StoragePool    *StoragePool `json:"-"`

	Folders  []Folder  `json:"-"`
	Webhooks []Webhook `json:"-"`
}

type UserLoginValidation struct {
	Username string `validate:"required,min=3,max=32" form:"username"`
	Password string `validate:"required,min=8,bcryptlen" form:"password"`
}

type UserRegisterValidation struct {
	Username string `validate:"required,min=3,max=32"`
	Password string `validate:"required,min=8,bcryptlen"`
	Admin    *bool  `validate:"required,boolean"`
}
