package web

import (
	"bytes"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"golden_eye/sqlc"
)

// kioskRouter mirrors the production middleware order: rememberPeer, then
// RealIP, then the localOnly group.
func kioskRouter() http.Handler {
	r := chi.NewRouter()
	r.Use(rememberPeer)
	r.Use(middleware.RealIP)
	r.Group(func(r chi.Router) {
		r.Use(localOnly)
		r.Get("/kiosk", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	})
	return r
}

func TestLocalOnly(t *testing.T) {
	cases := []struct {
		name    string
		peer    string
		host    string
		headers map[string]string
		want    int
	}{
		{"ipv4 loopback", "127.0.0.1:50000", "localhost:5000", nil, http.StatusOK},
		{"ipv6 loopback", "[::1]:50000", "[::1]:5000", nil, http.StatusOK},
		{"loopback host by IP", "127.0.0.1:50000", "127.0.0.1:5000", nil, http.StatusOK},
		{"same-origin fetch", "127.0.0.1:50000", "localhost:5000", map[string]string{"Origin": "http://localhost:5000"}, http.StatusOK},
		{"LAN client", "192.168.1.20:50000", "192.168.1.50:5000", nil, http.StatusForbidden},
		{"LAN client spoofing X-Forwarded-For", "192.168.1.20:50000", "localhost:5000", map[string]string{"X-Forwarded-For": "127.0.0.1"}, http.StatusForbidden},
		{"LAN client spoofing X-Real-IP", "192.168.1.20:50000", "localhost:5000", map[string]string{"X-Real-Ip": "127.0.0.1"}, http.StatusForbidden},
		{"local tunnel relaying a remote client", "127.0.0.1:50000", "localhost:5000", map[string]string{"Cf-Connecting-Ip": "203.0.113.9"}, http.StatusForbidden},
		{"local proxy with Forwarded", "127.0.0.1:50000", "localhost:5000", map[string]string{"Forwarded": "for=203.0.113.9"}, http.StatusForbidden},
		{"DNS rebinding host", "127.0.0.1:50000", "evil.example:5000", nil, http.StatusForbidden},
		{"other web page in the local browser", "127.0.0.1:50000", "localhost:5000", map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
	}
	h := kioskRouter()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/kiosk", nil)
			req.RemoteAddr = tc.peer
			req.Host = tc.host
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

func TestKioskWHEPPath(t *testing.T) {
	for path, want := range map[string]bool{
		"tapo-40-preview/whep": true,
		"tapo-40-preview/whep/6f1c7e2a-0d7b-4c39-9b1e-3c5d2f8a9e10": true,
		"tapo-40/whep":             false, // recording path, not the preview
		"tapo-40-preview/whip":     false, // publishing
		"tapo-40-preview/../x":     false,
		"tapo-40-preview/whep/a/b": false,
	} {
		if got := kioskWHEPPath.MatchString(path); got != want {
			t.Errorf("%q: match = %v, want %v", path, got, want)
		}
	}
}

func TestKioskRender(t *testing.T) {
	tmpl, err := template.New("").ParseFS(embedFS, "templates/kiosk.html")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	err = tmpl.ExecuteTemplate(&buf, "kiosk.html", map[string]any{
		"Cameras":    []sqlc.Camera{{ID: 1, Name: "tapo-40", RtspUrl: "rtsp://u:secret@x/1", Enabled: true}},
		"WebRTCBase": "/kiosk/webrtc",
	})
	if err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		`data-whep="/kiosk/webrtc/tapo-40-preview/whep"`,
		`<video muted autoplay playsinline`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("kiosk page missing %q", want)
		}
	}
	if strings.Contains(out, "secret") {
		t.Error("kiosk page leaks the RTSP URL")
	}
}
