package tusupload

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

func rewriteTusUploadURLWithBaseURL(r *http.Request, raw string, rawBaseURL string) string {
	if raw == "" {
		return raw
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if !strings.HasPrefix(parsed.Path, BasePath) {
		return raw
	}

	origin := publicBaseURL(rawBaseURL)
	parsed.User = nil
	parsed.Scheme, parsed.Host = "", ""
	if origin != nil {
		parsed.Scheme, parsed.Host = origin.Scheme, normalizeHostPort(origin.Scheme, origin.Host)
	}
	return parsed.String()
}

func rewriteTusUploadConcatHeaderWithBaseURL(r *http.Request, raw string, rawBaseURL string) string {
	if raw == "" {
		return raw
	}

	parts := strings.Fields(raw)
	if len(parts) == 0 {
		return raw
	}

	changed := false
	for i, part := range parts {
		if prefix, ok := tusConcatPrefix(part); ok {
			rewrite := prefix + rewriteTusUploadURLWithBaseURL(r, strings.TrimPrefix(part, prefix), rawBaseURL)
			if rewrite != part {
				parts[i] = rewrite
				changed = true
			}
			continue
		}

		rewrite := rewriteTusUploadURLWithBaseURL(r, part, rawBaseURL)
		if rewrite != part {
			parts[i] = rewrite
			changed = true
		}
	}
	if !changed {
		return raw
	}
	return strings.Join(parts, " ")
}

func tusConcatPrefix(part string) (string, bool) {
	for _, prefix := range []string{"partial;", "final;"} {
		if strings.HasPrefix(part, prefix) {
			return prefix, true
		}
	}
	return "", false
}

func publicBaseURL(raw string) *url.URL {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil
	}
	// Old installations often retain the loopback default behind a proxy.
	// A relative Location keeps the client on the origin it already uses.
	host := parsed.Hostname()
	if strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback() {
		return nil
	}
	return parsed
}

func normalizeHostPort(scheme, hostport string) string {
	if host, port, err := net.SplitHostPort(hostport); err == nil {
		if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
			if strings.Contains(host, ":") {
				return "[" + strings.Trim(host, "[]") + "]"
			}
			return host
		}
		return net.JoinHostPort(host, port)
	}
	return strings.TrimSpace(hostport)
}
