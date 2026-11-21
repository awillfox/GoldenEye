// Package upload copies finished recording segments and their thumbnails from
// RECORDINGS_DIR to S3. The local files are kept; S3 holds a second copy that
// playback prefers. Rows are found through the recordings table, so segments
// recorded before S3 was configured are back-filled the same way.
package upload

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golden_eye/internal/storage"
	"golden_eye/sqlc"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// idleBeforeUpload is how long a segment must go unmodified before it counts
	// as finished. ffmpeg writes a fragment at every keyframe (a few seconds),
	// so a file still being recorded never stays idle this long.
	idleBeforeUpload = 90 * time.Second
	pageSize         = 100
)

// Uploader periodically uploads pending recordings.
type Uploader struct {
	q             *sqlc.Queries
	store         *storage.Store
	recordingsDir string
	interval      time.Duration
	now           func() time.Time
}

// New creates an Uploader.
func New(db *pgxpool.Pool, store *storage.Store, recordingsDir string, interval time.Duration) *Uploader {
	return &Uploader{
		q:             sqlc.New(db),
		store:         store,
		recordingsDir: recordingsDir,
		interval:      interval,
		now:           time.Now,
	}
}

// Run uploads on a fixed interval until ctx is cancelled.
func (u *Uploader) Run(ctx context.Context) {
	// Same resolution as the indexer, so keys derive from the same root the
	// stored absolute paths were built from.
	if resolved, err := filepath.EvalSymlinks(u.recordingsDir); err == nil {
		u.recordingsDir = resolved
	}
	if abs, err := filepath.Abs(u.recordingsDir); err == nil {
		u.recordingsDir = abs
	}
	slog.Info("uploader started", "bucket", u.store.Bucket(), "dir", u.recordingsDir, "interval", u.interval)

	ticker := time.NewTicker(u.interval)
	defer ticker.Stop()
	for {
		u.pass(ctx)
		select {
		case <-ctx.Done():
			slog.Info("uploader stopped")
			return
		case <-ticker.C:
		}
	}
}

// passStats counts the outcome of one pass, for a single summary log line.
type passStats struct {
	segments, thumbnails, waiting, missing, failed int
}

// pass walks every pending row once, page by page.
func (u *Uploader) pass(ctx context.Context) {
	var st passStats
	var afterID int64
	for ctx.Err() == nil {
		rows, err := u.q.ListPendingUploads(ctx, sqlc.ListPendingUploadsParams{AfterID: afterID, Limit: pageSize})
		if err != nil {
			slog.Error("uploader: list pending", "err", err)
			return
		}
		for _, row := range rows {
			u.uploadRow(ctx, row, &st)
			afterID = row.ID
		}
		if len(rows) < pageSize {
			break
		}
	}
	if st.segments+st.thumbnails+st.missing+st.failed > 0 {
		slog.Info("uploader pass",
			"segments", st.segments, "thumbnails", st.thumbnails,
			"waiting", st.waiting, "missing_local", st.missing, "failed", st.failed)
	}
}

func (u *Uploader) uploadRow(ctx context.Context, row sqlc.ListPendingUploadsRow, st *passStats) {
	if row.S3SizeBytes != row.SizeBytes {
		u.uploadSegment(ctx, row, st)
	}
	if row.ThumbnailPath.Valid && row.ThumbnailPath.String != "" && !row.ThumbnailS3Key.Valid {
		u.uploadThumbnail(ctx, row, st)
	}
}

func (u *Uploader) uploadSegment(ctx context.Context, row sqlc.ListPendingUploadsRow, st *passStats) {
	info, err := os.Stat(row.Path)
	if err != nil {
		// Gone from disk (deleted by hand, or rotation is about to drop the row).
		// Nothing to upload; the row stays pending and is counted each pass.
		st.missing++
		return
	}
	if !readyToUpload(info.Size(), info.ModTime(), row.SizeBytes, u.now()) {
		st.waiting++
		return
	}

	key := objectKey(u.recordingsDir, row.Path)
	if err = u.store.PutFile(ctx, key, row.Path, info.Size(), "video/mp4"); err != nil {
		st.failed++
		slog.Warn("uploader: segment", "id", row.ID, "path", row.Path, "err", err)
		return
	}
	err = u.q.MarkSegmentUploaded(ctx, sqlc.MarkSegmentUploadedParams{
		ID:          row.ID,
		S3Key:       pgtype.Text{String: key, Valid: true},
		S3SizeBytes: pgtype.Int8{Int64: info.Size(), Valid: true},
	})
	if err != nil {
		st.failed++
		slog.Warn("uploader: mark segment uploaded", "id", row.ID, "err", err)
		return
	}
	st.segments++
}

func (u *Uploader) uploadThumbnail(ctx context.Context, row sqlc.ListPendingUploadsRow, st *passStats) {
	path := row.ThumbnailPath.String
	info, err := os.Stat(path)
	if err != nil {
		st.missing++
		return
	}

	key := objectKey(u.recordingsDir, path)
	if err = u.store.PutFile(ctx, key, path, info.Size(), "image/jpeg"); err != nil {
		st.failed++
		slog.Warn("uploader: thumbnail", "id", row.ID, "path", path, "err", err)
		return
	}
	err = u.q.MarkThumbnailUploaded(ctx, sqlc.MarkThumbnailUploadedParams{
		ID:             row.ID,
		ThumbnailS3Key: pgtype.Text{String: key, Valid: true},
	})
	if err != nil {
		st.failed++
		slog.Warn("uploader: mark thumbnail uploaded", "id", row.ID, "err", err)
		return
	}
	st.thumbnails++
}

// readyToUpload reports whether a segment is finished and already indexed at
// its final size. Requiring the on-disk size to equal the indexed size_bytes
// means the recorded s3_size_bytes will match size_bytes, so the row leaves the
// pending set instead of being uploaded again on every pass until the indexer
// catches up.
func readyToUpload(diskSize int64, modTime time.Time, indexed pgtype.Int8, now time.Time) bool {
	if now.Sub(modTime) < idleBeforeUpload {
		return false
	}
	return indexed.Valid && indexed.Int64 == diskSize
}

// objectKey maps a file under recordingsDir to its object key: the relative
// path with forward slashes, e.g. "front-door/2026-11-21_12-00-00.mp4" or
// ".thumbs/42.jpg". A path outside recordingsDir (RECORDINGS_DIR changed since
// it was indexed) falls back to its last two path elements.
func objectKey(recordingsDir, path string) string {
	rel, err := filepath.Rel(recordingsDir, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		rel = filepath.Join(filepath.Base(filepath.Dir(path)), filepath.Base(path))
	}
	return filepath.ToSlash(rel)
}
