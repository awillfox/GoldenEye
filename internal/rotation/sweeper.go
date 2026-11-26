package rotation

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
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
	mu       sync.Mutex // serializes the hourly sweep and manual runs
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
	sw.runLogged(ctx)

	for {
		select {
		case <-ctx.Done():
			slog.Info("rotation sweeper stopped")
			return
		case <-ticker.C:
			sw.runLogged(ctx)
		}
	}
}

// Result reports what one sweep removed.
type Result struct {
	DeletedRows    int `json:"deleted_rows"`
	DeletedFiles   int `json:"deleted_files"`
	AlreadyMissing int `json:"already_missing"`
	DeletedObjects int `json:"deleted_objects"`
}

func (sw *Sweeper) runLogged(ctx context.Context) {
	if _, err := sw.Sweep(ctx); err != nil {
		slog.Error("rotation sweep: delete old recordings", "err", err)
	}
}

// Sweep deletes all recordings older than retention_days from the DB, the
// filesystem and S3. Safe to call concurrently with Run: sweeps are serialized.
func (sw *Sweeper) Sweep(ctx context.Context) (Result, error) {
	sw.mu.Lock()
	defer sw.mu.Unlock()

	days := int32(sw.settings.Get().RetentionDays) //nolint:gosec
	paths, err := sw.q.DeleteOldRecordings(ctx, days)
	if err != nil {
		return Result{}, err
	}

	res := Result{DeletedRows: len(paths)}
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
				res.AlreadyMissing++
			} else {
				slog.Warn("rotation sweep: remove file", "path", row.Path, "err", removeErr)
			}
		} else {
			res.DeletedFiles++
		}
		if row.ThumbnailPath.Valid && row.ThumbnailPath.String != "" {
			_ = os.Remove(row.ThumbnailPath.String)
		}
	}

	res.DeletedObjects = sw.deleteObjects(ctx, keys)

	if len(paths) > 0 {
		slog.Info("rotation sweep complete",
			"deleted_rows", res.DeletedRows,
			"deleted_files", res.DeletedFiles,
			"already_missing", res.AlreadyMissing,
			"deleted_objects", res.DeletedObjects,
		)
	}

	for dir := range dirs {
		pruneEmptyDir(dir)
	}
	return res, nil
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
