# Changelog

All notable changes to `whatsapp-sticker-bot` are documented in this file.

## [Unreleased] - 2027-01-01

### Added
- `OPTIMIZATION.md` and `implementation-plan.md` documenting anti-ban hardening, FFmpeg video sticker quality improvements, and pure-Go environment standardization.
- `MESSAGE_SEND_JITTER_MS` (default `500` ms) in `internal/config/config.go` and `.env.example` for randomized outbox send pacing using `crypto/rand`.
- `Limiter.AllowNotice(key, cooldown)` in `internal/ratelimit/ratelimit.go` to rate-limit warning replies per JID and avoid spam loops.
- Shared `videoScaleFilter` and `buildVideoQualityLadder` helpers in `internal/media/sticker.go` for sharper animated WebP encoding and gradual size-budget fallback.
- Unit tests: `TestOutboxSendJitterAddsDelayWithinRange`, `TestAllowNoticeCooldownPerKey`, and `TestVideoScaleFilterAndQualityLadder`.

### Changed
- **Anti-Ban & Session Hygiene:**
  - `internal/outbox/outbox.go`: added randomized `SendJitter` to `waitTurn`.
  - `internal/bot/handler.go`: added humanized jitter before `MarkRead` (150–400 ms) and minimum `composing` window (150–350 ms).
  - `internal/hygiene/hygiene.go`: increased App State pacing jitter to 600–1400 ms and paced consecutive archive mutations in `flushPendingArchivesLocked`.
  - `internal/bot/client.go`: wired `SendJitter` into `outbox.New`, and disabled `EnableAutoReconnect` + called `Disconnect()` on fatal `LoggedOut` / `StreamReplaced` events.
- **Video Sticker Quality (`.sv` & `.sa`, 512x512 WebP <= 500 KB):**
  - `internal/media/args.go`: raised default `.sv` quality from `50` to `72` (updated `internal/media/args_test.go`).
  - `internal/media/sticker.go` & `internal/media/soundsticker.go`: switched scaling to `flags=lanczos+accurate_rnd+full_chroma_int`, `yuv420p` for opaque `crop`/`fill` and `yuva420p` for transparent `full`/`contain`, `-compression_level 4 -preset default`, and smoother adaptive fallback ladders (`.sa` initial video `q=70`).
- **Pure-Go Documentation & Config:**
  - Rewrote `AGENTS.md` to reflect the Go `1.27.4` (`CGO_ENABLED=0`), `whatsmeow`, `modernc.org/sqlite`, and `ffmpeg`/`ffprobe` architecture.
  - Updated `README.md`, `.env.example`, `go.mod`, and `go.sum` (`go mod tidy`).

## [b0a0a67] - 2026-12-31

### Fixed
- `internal/hygiene/hygiene.go`: resolved alternate JID (`LID <-> PN`) and populated `LastSystemMessageTimestamp` in `BuildArchiveChatPatch`, queued failed/offline archives for retry via `StartCleanupScheduler`, and ensured `clearChat` + `deleteChat` still proceed when a `deleteMessageForMe` chunk fails.
- Updated `PROJECT_CONTEXT.md` from legacy Node.js/Baileys context to Go/`whatsmeow`.
