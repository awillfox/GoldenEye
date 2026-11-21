# GoldenEye

Self-hosted NVR. Connects to IP cameras over RTSP, records continuously to disk, and serves a dashboard for live viewing and playback behind a login.

## How It Works

```
IP cameras ──RTSP──► mediamtx ──► fMP4 segments on disk
                         │
                    HLS (on demand)
                         │
browser ◄── auth ── goldeneye ──► PostgreSQL
```

- **mediamtx** pulls each camera once and serves both the recorder and HLS from one connection
- **goldeneye** is the Go control plane: camera management, auth, rotation, dashboard, optional S3 copy of recordings

## Prerequisites

- Go 1.22+
- PostgreSQL (running, accessible)
- `task` CLI — `go install github.com/go-task/task/v3/cmd/task@latest`
- `atlas` CLI — https://atlasgo.io/docs
- `sqlc` CLI — https://sqlc.dev

mediamtx and Tailwind CLI are downloaded automatically by `task dev` / `task css`.

## Quick Start

```bash
# 1. Copy and fill config
cp .env.example .env
# edit .env: set PSQL_URL, MASTER_KEY, ADMIN_USER, ADMIN_PASS

# 2. Generate MASTER_KEY
openssl rand -base64 32

# 3. Apply database schema
task migrate-dev

# 4. Build CSS + download hls.js
task css

# 5. Start (two terminals)
task mediamtx   # terminal 1
task run        # terminal 2
```

Open http://localhost:8080 and log in with your `ADMIN_USER` / `ADMIN_PASS`.

## Configuration

### `.env` — infrastructure/secrets (set once at deploy time)

| Variable | Default | Description |
|----------|---------|-------------|
| `PORT` | `8080` | HTTP listen port |
| `PSQL_URL` | — | PostgreSQL DSN (required) |
| `MASTER_KEY` | — | JWT signing secret, ≥ 32 bytes (required) |
| `ADMIN_USER` | — | Bootstrap admin username (first run only) |
| `ADMIN_PASS` | — | Bootstrap admin password (first run only) |
| `RECORDINGS_DIR` | `./recordings` | Where fMP4 segments are stored |
| `MEDIAMTX_API` | `http://127.0.0.1:9997` | mediamtx control API |
| `MEDIAMTX_HLS` | `http://127.0.0.1:8888` | mediamtx HLS endpoint |
| `MEDIAMTX_RTSP` | `rtsp://127.0.0.1:8554` | mediamtx RTSP endpoint |
| `S3_BUCKET` | — | Bucket for the S3 copy of recordings. Empty = S3 off |
| `S3_ENDPOINT` | — | S3 API URL, e.g. `http://192.168.1.50:9000`. Empty = AWS |
| `S3_REGION` | `us-east-1` | S3 region |
| `S3_ACCESS_KEY` / `S3_SECRET_KEY` | — | S3 credentials (required when `S3_BUCKET` is set) |
| `PREVIEW_VAAPI_DEVICE` | — | VA-API render node, e.g. `/dev/dri/renderD128`. Set = live-preview transcode runs on the Intel/AMD GPU (needs `intel-media-va-driver` or `mesa-va-drivers`, and the service user in group `render`). Empty = libx264 on the CPU |

### S3 video storage

With `S3_BUCKET` set, every finished segment and its thumbnail is copied to S3; the
local files stay where they are. Any S3-compatible server works (AWS, RustFS, MinIO,
R2); requests use path-style addressing.

- **Upload:** a worker runs every minute. A segment is uploaded once its file has not
  changed for 90 s and the indexer has recorded its final size. Recordings made before
  S3 was enabled are back-filled the same way. If a file grows after upload, it is
  uploaded again.
- **Object keys** mirror `RECORDINGS_DIR`: `<camera>/<YYYY-MM-DD_HH-MM-SS>.mp4` and
  `.thumbs/<id>.jpg`.
- **Playback:** `/vod/{id}` and `/thumbnail/{id}` stream from S3 through GoldenEye
  (login enforced, Range/seek supported). Until a segment is uploaded, or if S3 fails,
  they serve the local file.
- **Rotation** deletes the S3 objects together with the rows and local files. A
  failed S3 delete is logged and leaves the object orphaned in the bucket.
- The bucket is created on startup if missing. If S3 is unreachable at startup,
  GoldenEye exits instead of running without the copy.

### `config.json` — runtime settings (editable from dashboard)

| Key | Default | Description |
|-----|---------|-------------|
| `retention_days` | `30` | Delete recordings older than N days |
| `segment_minutes` | `10` | Length of each recorded segment |

## Adding Cameras

1. Log in as admin
2. Dashboard → **+ Add Camera**
3. Name: URL-safe slug (e.g. `front-door`)
4. RTSP URL: `rtsp://user:pass@192.168.1.10:554/stream`

GoldenEye registers the camera with mediamtx immediately. Recording starts within seconds.

> **H.265 note:** Browser HLS playback of H.265 is limited (Safari only). Configure cameras to output H.264 for broadest compatibility.

## Dashboard

| Page | Path | Description |
|------|------|-------------|
| Live view | `/` | Camera grid; click **▶ Watch Live** to open HLS stream |
| Recordings | `/recordings` | Browse and play back recorded segments |
| Settings | Nav → Settings | Adjust retention and segment length (admin only) |

## Deployment

```bash
# Build static binary
task build   # outputs bin/goldeneye

# Copy to server
rsync bin/goldeneye bin/mediamtx mediamtx.yml config.json user@host:/app/goldeneye/

# Copy .env (adjust PSQL_URL host to localhost if Postgres is on the same machine)
scp .env user@host:/app/goldeneye/.env

# On the server — create systemd services
# See: /etc/systemd/system/mediamtx.service
#      /etc/systemd/system/goldeneye.service
sudo systemctl enable --now mediamtx goldeneye
```

If running on a port below 1024, add to the goldeneye service unit:
```ini
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
```

## Live preview & audio

The live preview uses **WebRTC (WHEP)**, proxied (auth-gated) through GoldenEye at
`/webrtc/<path>/whep`. WebRTC is used instead of HLS because it carries the cameras' **G711
(`pcm_alaw`) audio**, which the HLS muxer drops.

Each enabled camera gets two mediamtx paths:

| Path | Purpose | Cost |
|------|---------|------|
| `<name>` | Native stream, 24/7 recording | Codec copied — no transcode |
| `<name>-preview` | Browser preview (WebRTC) | On-demand H264 transcode |

The preview path runs `ffmpeg` **only while someone is watching** (`runOnDemand`, stops 10s
after the last viewer). It transcodes video to **H264** — browsers can't decode H265 over
WebRTC — while **copying the G711 audio** through untouched. Recording is unaffected and keeps
the camera's native codec.

The transcode defaults to software `libx264 -preset ultrafast`. If CPU is a concern and the
host has a GPU, switch the encoder in `buildPreviewPathConfig` (`internal/camera/service.go`)
to a hardware encoder, e.g. `-c:v h264_nvenc` (NVIDIA) or `-c:v h264_vaapi` (Intel/AMD).

WebRTC media flows over **UDP :8189** directly from the browser to the host (see
`webrtcLocalUDPAddress` in `mediamtx.yml`); that port must be reachable on the LAN/VPN.

## Development

```bash
task dev          # mediamtx + Tailwind watch + go run (all in one)
task test         # go test ./...
task fmt          # go fmt ./...
```

### Schema changes

```bash
# 1. Edit schema.hcl
# 2. Apply to dev DB
task migrate-dev
# 3. Regenerate schema.sql
task generate-sql-schema
# 4. Regenerate sqlc queries
task sqlcgen
```

### Adding a SQL query

1. Add to `internal/sql/<feature>.sql` with sqlc annotation
2. `task sqlcgen`
3. Commit the `.sql` file and regenerated `sqlc/` together

## Security Notes

- RTSP URLs (including credentials) are stored plaintext in the database. Secure your DB and backups accordingly. AES-GCM encryption is a planned enhancement.
- mediamtx binds to `127.0.0.1` only. Do not expose ports 8554/8888/9997 externally.
- All live HLS streams are served through goldeneye's auth-gated proxy — direct mediamtx access is not possible from outside the host.
- `MASTER_KEY` rotation invalidates all active sessions (users must re-login). It does not affect stored passwords.
