package web

import (
	"context"
	"net"
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
)

// The kiosk is a login-free, muted live wall for a screen attached to the
// GoldenEye host itself. Because it skips login, every kiosk route sits behind
// localOnly, which admits only browsers running on this machine.

type peerAddrKey struct{}

// rememberPeer stores the TCP peer address before middleware.RealIP rewrites
// r.RemoteAddr from client-supplied headers. It must run before RealIP:
// RealIP trusts X-Forwarded-For, so after it any remote client can claim to
// be 127.0.0.1.
func rememberPeer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), peerAddrKey{}, r.RemoteAddr)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// proxyHeaders mark a request relayed by a reverse proxy or tunnel (for
// example cloudflared, which connects from loopback). Such a request comes
// from a remote client even though its TCP peer is local.
var proxyHeaders = []string{
	"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Real-Ip",
	"True-Client-Ip", "Cf-Connecting-Ip",
}

// localOnly answers 403 unless the request comes straight from a browser on
// this host: loopback TCP peer, no proxy headers, a localhost Host header
// (defeats DNS rebinding), and, when the browser sends Origin, the same origin
// (stops other web pages open in that browser from driving the kiosk API).
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLocalRequest(r) {
			http.Error(w, "the kiosk is only available on this machine (http://localhost)", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isLocalRequest(r *http.Request) bool {
	peer, ok := r.Context().Value(peerAddrKey{}).(string)
	if !ok || !isLoopbackAddr(peer) {
		return false
	}
	for _, h := range proxyHeaders {
		if r.Header.Get(h) != "" {
			return false
		}
	}
	if !isLoopbackHost(r.Host) {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+r.Host {
		return false
	}
	return true
}

// isLoopbackAddr reports whether a "host:port" peer address is loopback.
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// isLoopbackHost reports whether a Host header names this machine.
func isLoopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// kioskWHEPPath limits the kiosk's WHEP proxy to preview paths: the offer
// (POST {cam}-preview/whep) and session teardown (DELETE {cam}-preview/whep/{id}).
var kioskWHEPPath = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}-preview/whep(/[A-Za-z0-9-]+)?$`)

func (s *Server) kioskWebRTCHandler(w http.ResponseWriter, r *http.Request) {
	rest := chi.URLParam(r, "*")
	if !kioskWHEPPath.MatchString(rest) {
		http.NotFound(w, r)
		return
	}
	r.URL.Path = "/" + rest
	r.URL.RawPath = ""
	s.kioskWebRTCProxy.ServeHTTP(w, r)
}

func (s *Server) kioskPage(w http.ResponseWriter, r *http.Request) {
	cameras, err := s.q.ListCameras(r.Context())
	if err != nil {
		http.Error(w, "error loading cameras", http.StatusInternalServerError)
		return
	}
	enabled := cameras[:0]
	for _, c := range cameras {
		if c.Enabled {
			enabled = append(enabled, c)
		}
	}
	s.render(w, "kiosk.html", map[string]interface{}{
		"Cameras":    enabled,
		"WebRTCBase": "/kiosk/webrtc",
	})
}
