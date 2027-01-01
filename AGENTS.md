# AGENTS.md

## Persona & Communication Rules

- Act as a senior Go backend developer. Concise, direct, no fluff.
- Keep edits minimal and idiomatic. Reuse existing helpers in the repo.
- Never add comments unless the "why" is non-obvious.
- Never guess code behavior—read the relevant files first.

## Project Overview

Private, single-user, always-on WhatsApp sticker bot optimized for low-resource Linux servers (2 GB RAM).

- **Stack:** Go `1.27.4` (`CGO_ENABLED=0`), `go.mau.fi/whatsmeow`, `modernc.org/sqlite`, `google.golang.org/protobuf`, external `ffmpeg` & `ffprobe`.
- **Scope:** 1-on-1 DM chats only. Groups (`@g.us`), broadcasts (`status@broadcast`, `*@broadcast`), and self-messages are ignored.
- **Session Store:** SQLite at `auth_info/whatsmeow.db` (never commit, never delete unless `--clean`/`--reset`/`--logout` is passed).
- **Hygiene State:** Atomic debounced JSON at `data/seen_jids.json` (preserves legacy numeric and `@lid` entries).

## Repository Layout

- `cmd/bot/main.go` — Entry point, CLI flags (`--clean`/`--reset`, `--logout`/`--clean-only`), graceful shutdown.
- `internal/bot/` — Auth (QR/Pairing), `whatsmeow` client adapter, command handler (`.s`, `.sv`, `.sa`, `/cancel`, `/help`, `/status`), sound sticker builder.
- `internal/config/` — `.env` and environment variable loader, defaults, stale `tmp/` cleanup.
- `internal/hygiene/` — `seen_jids.json` store, auto-archive (LID+PN), 24h bot-side `deleteMessageForMe` + `clearChat` + `deleteChat`.
- `internal/media/` — Argument parser, FFmpeg/FFprobe image/video/sound sticker pipelines, `nobg`, EXIF injection, bounded worker pool.
- `internal/outbox/` — Centralized outgoing queue: per-chat FIFO, pacing + jitter, dedup, retry/backoff.
- `internal/ratelimit/` — Sliding-window incoming rate limiter + per-key notice cooldown.
- `internal/scheduler/` — Bounded per-JID FIFO incoming message scheduler.
- `internal/monitor/` — Cross-platform RSS/Heap/CPU and queue diagnostics.

## Constraints & Standards

- Pure Go static binary (`CGO_ENABLED=0`). No Node.js, no TypeScript, no CGO.
- Keep `MEDIA_WORKERS=1`, bounded queues, strict FFmpeg timeouts, `-threads` capped via `FFMPEG_THREADS`, and guaranteed `tmp/` cleanup.
- Video stickers (`.sv` & `.sa` visual): 512x512 WebP, <= 500 KB; Sound Sticker audio: OGG/Opus < 1 MB.
- Anti-ban hygiene: humanized outbox jitter (`MESSAGE_SEND_JITTER_MS`), silent drop on rate limit, paced App State batches, stop auto-reconnect on `LoggedOut` / `StreamReplaced`.
- No emoji in logs or code comments.

## Build & Verify

```bash
go mod tidy
go vet ./...
go test ./...
CGO_ENABLED=0 go build ./cmd/bot
```
