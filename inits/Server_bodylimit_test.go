package inits

import "testing"

func TestUploadRoutesUseTheirOwnBodyLimit(t *testing.T) {
	for path, want := range map[string]bool{
		"/api/file/upload":                    true,
		"/api/v2/uploads/simple":              true,
		"/api/uploads/*":                      true,
		"/api/v2/uploads/:upload_id/finalize": false,
		"/api/file/thumbnail":                 false,
	} {
		if got := hasOwnBodyLimit(path); got != want {
			t.Errorf("%s: got %v, want %v", path, got, want)
		}
	}
}
