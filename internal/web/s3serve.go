package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"syscall"

	"golden_eye/internal/storage"
)

// serveObject streams an S3 object to the client, passing the request's Range
// header through so the browser can seek. It reports whether the request was
// answered; false means nothing was written and the caller should fall back to
// the local file.
func (s *Server) serveObject(w http.ResponseWriter, r *http.Request, key, contentType, cacheControl string) bool {
	out, err := s.store.Get(r.Context(), key, r.Header.Get("Range"))
	if err != nil {
		if storage.IsInvalidRange(err) {
			// Let the local file answer: http.ServeFile computes the correct
			// 416 response with Content-Range: bytes */<size>.
			return false
		}
		slog.Warn("s3 get failed, serving local file", "key", key, "err", err)
		return false
	}
	defer out.Body.Close()

	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Accept-Ranges", "bytes")
	if cacheControl != "" {
		h.Set("Cache-Control", cacheControl)
	}
	if out.ContentLength != nil {
		h.Set("Content-Length", strconv.FormatInt(*out.ContentLength, 10))
	}
	if out.ETag != nil {
		h.Set("ETag", *out.ETag)
	}
	if out.LastModified != nil {
		h.Set("Last-Modified", out.LastModified.UTC().Format(http.TimeFormat))
	}

	status := http.StatusOK
	if out.ContentRange != nil {
		h.Set("Content-Range", *out.ContentRange)
		status = http.StatusPartialContent
	}
	w.WriteHeader(status)

	if _, err = io.Copy(w, out.Body); err != nil && !isClientGone(err) {
		slog.Warn("s3 stream interrupted", "key", key, "err", err)
	}
	return true
}

// isClientGone reports errors caused by the browser closing the connection,
// which happens on every seek and is not worth logging.
func isClientGone(err error) bool {
	// The S3 body is read under r.Context(), which is cancelled on disconnect.
	return errors.Is(err, context.Canceled) || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, http.ErrHandlerTimeout) || errors.Is(err, io.ErrClosedPipe)
}
