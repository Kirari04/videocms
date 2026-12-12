package auth

import (
	"crypto/hkdf"
	"crypto/sha256"
)

func (s *Service) subkey(purpose string) []byte {
	key, err := hkdf.Key(sha256.New, []byte(s.Config().JwtSecretKey), nil, "videocms/"+purpose, 32)
	if err != nil {
		panic(err)
	}
	return key
}
