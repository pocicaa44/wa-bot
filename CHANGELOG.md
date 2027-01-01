# Changelog

All notable changes to `whatsapp-sticker-bot` are documented in this file.

## [Unreleased] - 2027-01-01

### Fixed
- **WebSocket Close EOF Guard (`internal/bot/client.go`):** guarded `client.Disconnect()` with `client.IsConnected()` in `Shutdown()`, `LoggedOut`, and `StreamReplaced` handlers to avoid unnecessary close frames and EOF warnings on already-closed sockets.

### Changed
- **Faster Video Sticker Encoding (`.sv` & `.sa`, <= 500 KB):**
  - `internal/media/sticker.go` & `internal/media/soundsticker.go`: lowered `libwebp_anim`/`libwebp` `-compression_level` from `4` to `2` (keeping `lanczos`, `yuv420p`/`yuva420p`, and `-preset default`).
  - Trimmed `buildVideoQualityLadder` to 4 measured passes (`(fps,q) -> (12,55) -> (10,38) -> (8,28)`), capping initial `fps=12, q=60` when `dur > 6s`.
  - Trimmed `finalizeVideoWebPUnderLimit` presets in `soundsticker.go` to 4 steps (`512/15/60`, `512/12/42`, `512/10/30`, `384/8/25`).
  - Updated `TestVideoScaleFilterAndQualityLadder` in `internal/media/sticker_test.go`.

## [aec4d0b] - 2027-01-01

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
