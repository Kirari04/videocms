package middlewares

import (
	"crypto/sha256"
	"encoding/base64"
	"golang.org/x/net/html"
	"os"
	"strings"

	"github.com/labstack/echo/v4"
)

// Nuxt emits an inline import map and runtime config shared by the static
// SPA shells. Authorize the exact build output without allowing arbitrary JS.
func spaScripts() string {
	file, err := os.Open("public/index.html")
	if err != nil {
		return ""
	}
	defer file.Close()
	tokenizer := html.NewTokenizer(file)
	hashes := ""
	for {
		switch tokenizer.Next() {
		case html.ErrorToken:
			return hashes
		case html.StartTagToken:
			if tokenizer.Token().Data == "script" && tokenizer.Next() == html.TextToken {
				digest := sha256.Sum256(tokenizer.Text())
				hashes += " 'sha256-" + base64.StdEncoding.EncodeToString(digest[:]) + "'"
			}
		}
	}
}

func SecurityHeaders() echo.MiddlewareFunc {
	hashes := spaScripts()
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			h := c.Response().Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "no-referrer")
			path := c.Request().URL.Path
			ancestors := "'none'"
			if c.Request().TLS != nil || IsTrustedProxyHTTPS(c) {
				h.Set("Strict-Transport-Security", "max-age=31536000")
			}
			player := strings.HasPrefix(path, "/v/") && strings.Count(path, "/") == 2 && len(path) > 3
			shared := strings.HasPrefix(path, "/share-videos/") && strings.Count(path, "/") == 3
			captcha := path == "/captcha/challenge" || path == "/captcha/verify"
			if player || shared || captcha {
				ancestors = "*"
			} else {
				h.Set("X-Frame-Options", "DENY")
			}
			scripts := hashes
			styles := ""
			if player || shared || captcha || (strings.HasSuffix(path, "/download") && (strings.HasPrefix(path, "/v/") || strings.HasPrefix(path, "/share-videos/"))) {
				scripts = " 'unsafe-inline' https://cdn.jsdelivr.net https://cdn.plyr.io"
				styles = " https://cdn.jsdelivr.net https://cdn.plyr.io https://fonts.googleapis.com"
			}
			h.Set("Content-Security-Policy", "default-src 'self'; base-uri 'self'; object-src 'none'; form-action 'self'; "+
				"script-src 'self'"+scripts+" https://www.google.com/recaptcha/ https://www.gstatic.com/recaptcha/ https://*.hcaptcha.com https://hcaptcha.com https://challenges.cloudflare.com; "+
				"style-src 'self' 'unsafe-inline'"+styles+"; "+
				"font-src 'self' data: https://fonts.gstatic.com; img-src 'self' data: blob: https:; media-src 'self' blob:; worker-src 'self' blob:; "+
				"connect-src 'self' blob: https://api.iconify.design https://cdn.jsdelivr.net https://www.google.com https://www.gstatic.com https://*.hcaptcha.com https://hcaptcha.com https://challenges.cloudflare.com; frame-src 'self' https:; frame-ancestors "+ancestors)
			return next(c)
		}
	}
}
