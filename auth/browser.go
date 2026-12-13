package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"
)

const BrowserCookie = "vc_session"

// Browser clients send a non-secret, session-bound CSRF proof instead of
// the JWT. Bearer API clients continue to provide their own credential.
func BrowserProof(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "csrf_" + hex.EncodeToString(sum[:])
}

func BrowserRequestAllowed(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin"
	}
	origin := r.Header.Get("Origin")
	return origin == "" || origin == "https://"+r.Host || r.TLS == nil && origin == "http://"+r.Host
}

func Authorization(r *http.Request) string {
	header := r.Header.Get("Authorization")
	proof, ok := strings.CutPrefix(header, "Bearer csrf_")
	if !ok {
		return header
	}
	cookie, err := r.Cookie(BrowserCookie)
	if err != nil || !BrowserRequestAllowed(r) || subtle.ConstantTimeCompare([]byte(BrowserProof(cookie.Value)), []byte("csrf_"+proof)) != 1 {
		return ""
	}
	return "Bearer " + cookie.Value
}
