package services

import (
	"ch/kirari04/videocms/models"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateRemoteURLScheme(t *testing.T) {
	valid := []string{
		"http://example.com/video.mp4",
		"https://example.com/video.mp4",
	}
	for _, rawURL := range valid {
		if err := validateRemoteURLScheme(rawURL); err != nil {
			t.Fatalf("expected %s to be valid: %v", rawURL, err)
		}
	}

	invalid := []string{
		"ftp://example.com/video.mp4",
		"https:///missing-host",
	}
	for _, rawURL := range invalid {
		if err := validateRemoteURLScheme(rawURL); err == nil {
			t.Fatalf("expected %s to be invalid", rawURL)
		}
	}
}

func TestBlockedRemoteIPs(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "64:ff9b::1", "64:ff9b:1::1", "2002::1", "2001:db8::1", "2001::1", "100::1", "::ffff:0:1:2", "192.0.2.1", "198.51.100.1", "203.0.113.1",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"169.254.1.1",
		"224.0.0.1",
		"::1",
		"fc00::1",
		"100.64.0.1", "100.127.255.255", "0.1.2.3", "198.18.0.1", "198.19.255.255", "240.0.0.1", "255.255.255.255",
		"::ffff:100.64.0.1", "::ffff:198.18.0.1", "::", "fe80::1",
	}
	for _, rawIP := range blocked {
		if !isBlockedRemoteIP(net.ParseIP(rawIP)) {
			t.Fatalf("expected %s to be blocked", rawIP)
		}
	}

	for _, rawIP := range []string{"93.184.216.34", "100.63.255.255", "100.128.0.0", "198.17.255.255", "198.20.0.0", "2606:4700:4700::1111", "::ffff:93.184.216.34"} {
		if isBlockedRemoteIP(net.ParseIP(rawIP)) {
			t.Fatalf("expected %s public IP to be allowed", rawIP)
		}
	}
}

func TestSanitizeRemoteFileName(t *testing.T) {
	name := sanitizeRemoteFileName(`bad<>:"/\|?*.mp4`, 1)
	if strings.ContainsAny(name, `<>:"/\|?*`) {
		t.Fatalf("expected sanitized filename, got %q", name)
	}

	longName := sanitizeRemoteFileName(strings.Repeat("a", 160)+".mp4", 1)
	if len([]rune(longName)) > 128 {
		t.Fatalf("expected filename to be truncated to 128 runes, got %d", len([]rune(longName)))
	}
	if !strings.HasSuffix(longName, ".mp4") {
		t.Fatalf("expected extension to be preserved, got %q", longName)
	}
}

func TestRemoteBodyStopsBeforeWritingPastQuota(t *testing.T) {
	worker := encoderTestWorker(t, true, 1, 1)
	var output strings.Builder
	task := models.RemoteDownload{ReservedBytes: 3}
	if _, err := worker.copyRemoteBody(context.Background(), strings.NewReader("abcd"), &output, &task); err == nil || output.Len() > 3 {
		t.Fatal("over quota write")
	}
	if _, err := worker.copyRemoteBody(context.Background(), strings.NewReader("abc"), &output, &task); err != nil || output.String() != "abc" {
		t.Fatal("within quota", err)
	}
}

func TestLegacyPGSTrustIsScopedToOriginalURL(t *testing.T) {
	t.Setenv("PGSTrustedAddress", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/other", http.StatusFound)
	}))
	defer server.Close()
	original := server.URL + "/ocr"
	for _, tc := range []struct {
		path, trusted string
		allowed       bool
	}{
		{original, original, true}, {original, "", false}, {server.URL + "/other", original, false},
	} {
		req, err := http.NewRequest("HEAD", tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := DoPGSRequest(req, tc.trusted)
		if err != nil {
			if tc.allowed {
				t.Fatal(err)
			}
			continue
		}
		res.Body.Close()
		if !tc.allowed || res.StatusCode != http.StatusFound {
			t.Fatal("legacy trust changed URL or followed a redirect")
		}
	}
}
