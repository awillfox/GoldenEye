package rotation

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"golden_eye/internal/config"
	"golden_eye/internal/storage"
	"golden_eye/sqlc"

	"github.com/jackc/pgx/v5/pgxpool"
)

// maxDeleteBatch is the S3 DeleteObjects limit per request.
const maxDeleteBatch = 1000

// Sweeper periodically deletes recordings older than the configured retention period.
type Sweeper struct {
	db       *pgxpool.Pool
	q        *sqlc.Queries
	settings *config.Manager
	store    *storage.Store // nil when S3 is not configured
}

// New creates a Sweeper. store may be nil.
func New(db *pgxpool.Pool, settings *config.Manager, store *storage.Store) *Sweeper {
	return &Sweeper{
		db:       db,
		q:        sqlc.New(db),
		settings: settings,
		store:    store,
	}
}

// Run starts the hourly sweep loop. Blocks until ctx is cancelled.
func (sw *Sweeper) Run(ctx context.Context) {
	slog.Info("rotation sweeper started")
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()

	// Run once immediately on start to clean up after a restart.
	sw.sweep(ctx)

	for {
		select {
		case <-ctx.Done():
			slog.Info("rotation sweeper stopped")
			return
		case <-ticker.C:
			sw.sweep(ctx)
		}
	}
}

// sweep deletes all recordings older than retention_days from the DB, the
// filesystem and S3.
func (sw *Sweeper) sweep(ctx context.Context) {
	days := int32(sw.settings.Get().RetentionDays) //nolint:gosec
	paths, err := sw.q.DeleteOldRecordings(ctx, days)
	if err != nil {
		slog.Error("rotation sweep: delete old recordings", "err", err)
		return
	}

	deleted, missing := 0, 0
	dirs := make(map[string]struct{})
	keys := make([]string, 0, 2*len(paths))
	for _, row := range paths {
		if row.S3Key.Valid {
			keys = append(keys, row.S3Key.String)
		}
		if row.ThumbnailS3Key.Valid {
			keys = append(keys, row.ThumbnailS3Key.String)
		}
		dirs[filepath.Dir(row.Path)] = struct{}{}
		if removeErr := os.Remove(row.Path); removeErr != nil {
			if os.IsNotExist(removeErr) {
				missing++
			} else {
				slog.Warn("rotation sweep: remove file", "path", row.Path, "err", removeErr)
			}
		} else {
			deleted++
		}
		if row.ThumbnailPath.Valid && row.ThumbnailPath.String != "" {
			_ = os.Remove(row.ThumbnailPath.String)
		}
	}

	objectsDeleted := sw.deleteObjects(ctx, keys)

	if len(paths) > 0 {
		slog.Info("rotation sweep complete",
			"deleted_rows", len(paths),
			"deleted_files", deleted,
			"already_missing", missing,
			"deleted_objects", objectsDeleted,
		)
	}

	for dir := range dirs {
		pruneEmptyDir(dir)
	}
}

// deleteObjects removes the S3 copies of swept recordings and returns how many
// were deleted. The rows are already gone, so a failed batch leaves orphaned
// objects; they are logged with their keys rather than retried.
func (sw *Sweeper) deleteObjects(ctx context.Context, keys []string) int {
	if sw.store == nil {
		return 0
	}
	n := 0
	for start := 0; start < len(keys); start += maxDeleteBatch {
		batch := keys[start:min(start+maxDeleteBatch, len(keys))]
		if err := sw.store.Delete(ctx, batch...); err != nil {
			slog.Warn("rotation sweep: delete objects (orphaned in S3)",
				"count", len(batch), "first_key", batch[0], "err", err)
			continue
		}
		n += len(batch)
	}
	return n
}

// pruneEmptyDir removes dir if it is empty (ignores errors).
func pruneEmptyDir(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	if len(entries) == 0 {
		if err = os.Remove(dir); err == nil {
			slog.Debug("rotation sweep: removed empty dir", "dir", dir)
		}
	}
}
