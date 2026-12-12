package auth

import (
	"errors"
	"fmt"
	"time"

	"encoding/json"
	"github.com/labstack/echo/v4"
	"io"
	"net/http"
	"net/url"
	"strings"
)

func (s *Service) CaptchaValid(c echo.Context) (bool, error) {
	cfg := s.Config()
	if cfg.CaptchaEnabled == nil || !*cfg.CaptchaEnabled {
		return true, nil
	}

	var endpoint, field, secret string
	switch cfg.CaptchaType {
	case "recaptcha":
		endpoint, field, secret = "https://www.google.com/recaptcha/api/siteverify", "g-recaptcha-response", cfg.Captcha_Recaptcha_PrivateKey
	case "hcaptcha":
		endpoint, field, secret = "https://api.hcaptcha.com/siteverify", "h-captcha-response", cfg.Captcha_Hcaptcha_PrivateKey
	case "turnstile":
		endpoint, field, secret = "https://challenges.cloudflare.com/turnstile/v0/siteverify", "cf-turnstile-response", cfg.Captcha_Turnstile_PrivateKey
	default:
		return false, errors.New("invalid CAPTCHA provider")
	}
	token, err := captchaToken(c, field)
	if err != nil {
		return false, err
	}
	data := url.Values{"secret": {secret}, "remoteip": {c.RealIP()}, "response": {token}}
	req, err := http.NewRequestWithContext(c.Request().Context(), http.MethodPost, endpoint, strings.NewReader(data.Encode()))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := captchaClient.Do(req)
	if err != nil {
		return false, errors.New("CAPTCHA service unavailable")
	}
	defer res.Body.Close()
	var result struct{ Success bool }
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&result) != nil {
		return false, errors.New("CAPTCHA verification failed")
	}
	return result.Success, nil
}

var captchaClient = &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func captchaToken(c echo.Context, field string) (string, error) {
	token := c.FormValue(field)
	if token == "" {
		token = c.QueryParam(field)
	}
	if token == "" {
		var body map[string]string
		if err := c.Bind(&body); err == nil {
			token = body[field]
		}
	}
	if token == "" {
		return "", fmt.Errorf("%s is required", field)
	}
	if len(token) > 1500 {
		return "", fmt.Errorf("%s must be at most 1500 characters", field)
	}
	return token, nil
}
