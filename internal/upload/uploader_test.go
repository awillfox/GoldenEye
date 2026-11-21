package upload

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

func TestObjectKey(t *testing.T) {
	tests := []struct {
		name, dir, path, want string
	}{
		{"segment", "/rec", "/rec/front-door/2026-11-21_12-00-00.mp4", "front-door/2026-11-21_12-00-00.mp4"},
		{"thumbnail", "/rec", "/rec/.thumbs/42.jpg", ".thumbs/42.jpg"},
		{"outside dir falls back to last two elements", "/new", "/old/front-door/a.mp4", "front-door/a.mp4"},
		{"sibling dir with shared prefix is outside", "/rec", "/recordings2/cam/a.mp4", "cam/a.mp4"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := objectKey(tc.dir, tc.path); got != tc.want {
				t.Errorf("objectKey(%q, %q) = %q, want %q", tc.dir, tc.path, got, tc.want)
			}
		})
	}
}

func TestReadyToUpload(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	idle := now.Add(-idleBeforeUpload)
	indexed := func(n int64) pgtype.Int8 { return pgtype.Int8{Int64: n, Valid: true} }

	tests := []struct {
		name     string
		diskSize int64
		modTime  time.Time
		indexed  pgtype.Int8
		want     bool
	}{
		{"finished and indexed at final size", 100, idle, indexed(100), true},
		{"still being written", 100, now.Add(-5 * time.Second), indexed(100), false},
		{"indexer has not seen the final size yet", 150, idle, indexed(100), false},
		{"never indexed with a size", 100, idle, pgtype.Int8{}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := readyToUpload(tc.diskSize, tc.modTime, tc.indexed, now); got != tc.want {
				t.Errorf("readyToUpload = %v, want %v", got, tc.want)
			}
		})
	}
}
