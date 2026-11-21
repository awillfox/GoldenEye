package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"golden_eye/internal/storage"
)

// fakeS3 serves one object at /<bucket>/<key> (path-style) and honours a
// single "bytes=a-b" Range, like a real S3 server.
func fakeS3(t *testing.T, bucket, key string, body []byte) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/"+bucket+"/"+key {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `<?xml version="1.0"?><Error><Code>NoSuchKey</Code></Error>`)
			return
		}
		w.Header().Set("ETag", `"abc"`)
		rng := r.Header.Get("Range")
		if rng == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = w.Write(body)
			return
		}
		var start, end int
		if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &start, &end); err != nil || start >= len(body) {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			fmt.Fprint(w, `<?xml version="1.0"?><Error><Code>InvalidRange</Code></Error>`)
			return
		}
		end = min(end, len(body)-1)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(body)))
		w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(body[start : end+1])
	}))
}

func TestServeObject(t *testing.T) {
	body := []byte("0123456789")
	s3 := fakeS3(t, "bkt", "cam/a.mp4", body)
	defer s3.Close()

	srv := &Server{store: storage.New(storage.Config{
		Endpoint: s3.URL, Region: "us-east-1", Bucket: "bkt", AccessKey: "k", SecretKey: "s",
	})}

	tests := []struct {
		name       string
		key, rng   string
		wantServed bool
		wantStatus int
		wantBody   string
		wantRange  string
	}{
		{"whole object", "cam/a.mp4", "", true, http.StatusOK, "0123456789", ""},
		{"range for seeking", "cam/a.mp4", "bytes=2-4", true, http.StatusPartialContent, "234", "bytes 2-4/10"},
		{"missing object falls back", "cam/missing.mp4", "", false, 0, "", ""},
		{"unsatisfiable range falls back", "cam/a.mp4", "bytes=50-60", false, 0, "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/vod/1", nil)
			if tc.rng != "" {
				req.Header.Set("Range", tc.rng)
			}
			rr := httptest.NewRecorder()

			served := srv.serveObject(rr, req, tc.key, "video/mp4", "")
			if served != tc.wantServed {
				t.Fatalf("served = %v, want %v", served, tc.wantServed)
			}
			if !served {
				if rr.Body.Len() != 0 || len(rr.Header()) != 0 {
					t.Fatalf("fallback must write nothing, got headers %v body %q", rr.Header(), rr.Body.String())
				}
				return
			}
			if rr.Code != tc.wantStatus {
				t.Errorf("status = %d, want %d", rr.Code, tc.wantStatus)
			}
			if got := rr.Body.String(); got != tc.wantBody {
				t.Errorf("body = %q, want %q", got, tc.wantBody)
			}
			if got := rr.Header().Get("Content-Range"); got != tc.wantRange {
				t.Errorf("Content-Range = %q, want %q", got, tc.wantRange)
			}
			if got := rr.Header().Get("Content-Length"); got != strconv.Itoa(len(tc.wantBody)) {
				t.Errorf("Content-Length = %q, want %d", got, len(tc.wantBody))
			}
			if !strings.HasPrefix(rr.Header().Get("Content-Type"), "video/mp4") {
				t.Errorf("Content-Type = %q", rr.Header().Get("Content-Type"))
			}
		})
	}
}
