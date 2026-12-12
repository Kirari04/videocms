package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"

	"ch/kirari04/videocms/models"
	"ch/kirari04/videocms/sharing"
)

// Stable within one share version so the player can reuse its cookie and
// resume position. The public link UUID never appears in this identifier.
func (s *Service) SharedVideoID(share *models.FolderShare, id uint) string {
	payload := binary.BigEndian.AppendUint64(nil, uint64(id))
	mac := hmac.New(sha256.New, s.subkey("shared-video"))
	mac.Write([]byte(share.Token + "\x00" + share.AccessVersion + "\x00"))
	mac.Write(payload)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(payload))
}

func (s *Service) ResolveSharedVideo(share *models.FolderShare, handle string) (string, error) {
	if len(handle) != 54 || s.Config().JwtSecretKey == "" {
		return "", sharing.ErrOutsideShare
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(handle)
	if err != nil || len(raw) != 40 {
		return "", sharing.ErrOutsideShare
	}
	id := uint(binary.BigEndian.Uint64(raw))
	if id == 0 || !hmac.Equal([]byte(s.SharedVideoID(share, id)), []byte(handle)) {
		return "", sharing.ErrOutsideShare
	}
	var link models.Link
	if err := s.Deps.DB.Where("id = ? AND user_id = ?", id, share.UserID).First(&link).Error; err != nil {
		return "", sharing.ErrOutsideShare
	}
	if err := sharing.ContainsFolder(s.Deps.DB, share, link.ParentFolderID); err != nil {
		return "", err
	}
	return link.UUID, nil
}
