# WhatsApp Sticker Bot (Go / whatsmeow)

Private, always-on WhatsApp sticker bot built with Go and `go.mau.fi/whatsmeow`, optimized for low-resource Linux servers (**2 GB RAM**). Converts direct-message images, videos/GIFs, and audio into static stickers, animated 512x512 WebP stickers, and native WhatsApp Sound Stickers with bounded queues, controlled outgoing delivery, and structured resource monitoring.

## Prerequisites

- Go 1.26+ (`CGO_ENABLED=0` pure-Go static binary via `modernc.org/sqlite`)
- `ffmpeg` and `ffprobe` on `PATH` (or configured via `FFMPEG_PATH` / `FFPROBE_PATH`)

## Quick Start & Linux Production Build

Copy `.env.example` to `.env` and adjust settings if needed, then run:

```bash
go run ./cmd/bot
```

Build a stripped static binary for Linux (no CGO, no runtime dependencies besides `ffmpeg`/`ffprobe`):

```bash
# Linux x86_64
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o whatsapp-sticker-bot ./cmd/bot

# Linux ARM64 (e.g. Oracle Cloud Free Tier Ampere)
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -ldflags="-s -w" -o whatsapp-sticker-bot ./cmd/bot
```

Run on a 2 GB RAM Linux server with a soft Go heap limit:

```bash
GOMEMLIMIT=1200MiB ./whatsapp-sticker-bot
```

Reset the WhatsApp SQLite session (`./auth_info/whatsmeow.db`) — attempts remote unlink (`Logout`), deletes local session files (preserving `data/seen_jids.json`), and starts fresh QR/Pairing Code linking:

```bash
./whatsapp-sticker-bot --clean    # or --reset
# or during development:
go run ./cmd/bot --clean
```

To unlink and clear the session without immediately re-pairing (exit after reset):

```bash
./whatsapp-sticker-bot --logout   # or --reset-only / --clean-only
```

## Commands (DM Only)

- `.s` — Send or reply to an image for a static WebP sticker, or reply to a video for a static first-frame sticker.
- `.sv [seconds]` — Send or reply to a video/GIF for an animated WebP sticker (output 1–10s, default 10s).
- `.sa [seconds]` — Create a WhatsApp Sound Sticker from a video with audio, or by pairing a photo with an audio/voice note (videos without audio automatically fall back to a regular animated sticker).
- `/cancel` — Cancel a pending photo/audio Sound Sticker pairing.
- `/help` — Show command menu.
- `/status` — Check bot readiness (`ready`).

Group chats (`@g.us`), broadcasts (`status@broadcast`, `*@broadcast`), and self-messages are ignored.

## Environment Variables (`.env` or Process Env)

Configuration can be set via environment variables or a `.env` file in the project root (see [.env.example](.env.example)). Process environment variables take precedence over `.env`.

| Variable | Default | Description |
|---|---|---|
| `AUTH_METHOD` | interactive (`qr` default) | `qr` or `pairing` |
| `PHONE_NUMBER` | interactive if `pairing` | WhatsApp phone number (`0...` normalized to `62...`) |
| `SESSION_DB_PATH` | `./auth_info/whatsmeow.db` | SQLite session store path |
| `PACK_NAME` | `sm1` | Sticker EXIF pack name |
| `PACK_PUBLISHER` | `@imagoodppl` | Sticker EXIF pack publisher |
| `STICKER_FIT` | `fill` | Static image resize mode: `fill` or `contain` |
| `MEDIA_WORKERS` | `1` | Max concurrent media/FFmpeg conversion jobs (legacy alias: `MAX_CONCURRENT_FFMPEG`) |
| `MEDIA_QUEUE_MAX_SIZE` | `16` | Bounded pending media job queue capacity |
| `FFMPEG_THREADS` | `2` | FFmpeg `-threads` and `-filter_threads` cap per job |
| `MAX_MEDIA_SIZE_MB` | `20` | Max incoming image/video/audio download size (MB) |
| `MAX_MEDIA_DURATION_SECONDS` | `180` | Max incoming video/audio duration validated before FFmpeg |
| `MAX_CHATS_PER_MINUTE` | `20` | Incoming sliding-window rate limit |
| `MAX_CONCURRENT_CHATS` | `4` | Max concurrent per-JID incoming command workers |
| `INCOMING_QUEUE_MAX_SIZE` | `128` | Bounded incoming message queue capacity |
| `MESSAGE_SEND_DELAY_MS` | `1500` | Minimum pacing delay (ms) between consecutive outgoing messages (0 ms delay when idle) |
| `MESSAGE_QUEUE_MAX_SIZE` | `100` | Bounded outgoing message queue capacity |
| `MESSAGE_SEND_WORKERS` | `1` | Outgoing delivery worker count (per-chat FIFO preserved regardless of worker count) |
| `MESSAGE_MAX_RETRIES` | `3` | Max retry attempts for transient delivery failures (exponential backoff + jitter) |
| `RESOURCE_MONITOR_ENABLED` | `true` | Enable periodic `[Resource]` and per-job `[MediaDiag]` structured logs |
| `RESOURCE_LOG_INTERVAL_SECONDS` | `60` | Periodic resource snapshot interval (seconds) |
| `GO_MEMORY_LIMIT_MB` | `0` (disabled) | Optional `debug.SetMemoryLimit` soft cap in MB (or use `GOMEMLIMIT`) |
| `CHAT_RETENTION_HOURS` | `24` | Inactivity threshold before bot-side chat clear |
| `CLEANUP_INTERVAL_MINUTES` | `30` | Periodic cleanup interval |
| `FFMPEG_PATH` | `ffmpeg` (or Termux path) | Path to `ffmpeg` binary |
| `FFPROBE_PATH` | `ffprobe` (or Termux path) | Path to `ffprobe` binary |
| `WA_LOG_LEVEL` | silent (`Noop`) | Optional `whatsmeow` log level (`INFO`, `WARN`, `DEBUG`) |

## Project Structure

```text
whatsapp_bot/
├── cmd/bot/main.go            # Entry point, CLI flags, startup diagnostics, graceful shutdown
├── .env.example               # Low-resource 2 GB RAM server configuration template
├── internal/
│   ├── bot/                   # Auth (QR/Pairing), whatsmeow client, command handler, sound stickers
│   ├── config/                # Env & .env configuration, defaults, stale tmp cleanup
│   ├── hygiene/               # seen_jids.json persistence, auto-archive, 24h bot-side ClearChat+DeleteChat
│   ├── media/                 # Bounded media worker pool, file-backed FFmpeg pipeline, WebP EXIF
│   ├── monitor/               # Cross-platform RSS/Peak RSS/Heap/CPU & queue structured diagnostics
│   ├── outbox/                # Centralized outgoing queue: per-chat FIFO, pacing, dedup, retry/backoff
│   ├── ratelimit/             # Sliding-window incoming rate limiter
│   └── scheduler/             # Bounded per-JID FIFO incoming scheduler
├── auth_info/                 # SQLite session store (gitignored)
├── data/seen_jids.json        # Persisted chat hygiene state
└── tmp/                       # Temporary conversion files (auto-cleaned on startup/shutdown)
```

## Development & Testing

```bash
gofmt -w cmd internal
go vet ./...
go test -count=1 -v ./...
go build ./...
```
