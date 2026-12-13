package models

type Link struct {
	Model
	UUID           string  `gorm:"index"`
	CreationKey    string  `gorm:"size:96;uniqueIndex:idx_link_creation_key,where:creation_key <> ''" json:"-"`
	Name           string  `gorm:"size:128;"`
	Thumbnail      string  `gorm:"size:128;" json:"-"`
	File           File    `json:"-"`
	FileID         uint    `gorm:"index" json:"-"`
	User           User    `json:"-"`
	UserID         uint    `gorm:"index" json:"-"`
	ParentFolder   *Folder `json:"-"`
	ParentFolderID uint
	Tags           []*Tag `gorm:"many2many:tag_links;"`
}

type LinkListValidation struct {
	ParentFolderID uint `validate:"number" query:"ParentFolderID"`
	UserID         uint `validate:"number" query:"UserID"`
}

type LinkDeleteValidation struct {
	LinkID uint `validate:"required,number" form:"LinkID"`
}

type LinkUpdateValidation struct {
	LinkID uint   `validate:"required,number" form:"LinkID"`
	Name   string `validate:"required,min=1,max=120" form:"Name"`
}

type LinkThumbnailValidation struct {
	LinkID uint `validate:"required,number" form:"LinkID" json:"LinkID" query:"LinkID"`
}

type LinksDeleteValidation struct {
	LinkIDs []LinkDeleteValidation `validate:"required"`
}

type LinkGetValidation struct {
	LinkID uint `validate:"required,number" query:"LinkID"`
}

type LinkSearchValidation struct {
	Query  string `validate:"required,min=1,max=120" query:"Query"`
	UserID uint   `validate:"number" query:"UserID"`
}
