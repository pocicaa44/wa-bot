# Project Context — WhatsApp Sticker Bot (Go / whatsmeow)

## 1. Overview

Private, single-user, always-on WhatsApp sticker bot built with Go and `go.mau.fi/whatsmeow`, optimized for low-resource Linux servers (2 GB RAM). Converts direct-message images, videos/GIFs, and audio into static WebP stickers, animated WebP stickers, and native WhatsApp Sound Stickers with EXIF metadata, auto-archive, and 24-hour bot-side auto-delete.

- **Scope:** 1-on-1 DMs only. Group chats (`@g.us`), broadcasts (`status@broadcast`, `*@broadcast`), and self-messages are ignored.
- **Session Store:** SQLite (`modernc.org/sqlite`, pure Go, `CGO_ENABLED=0`) at `auth_info/whatsmeow.db`.
- **Hygiene State:** Atomic debounced JSON store at `data/seen_jids.json` (preserves legacy numeric and `@lid` entries).

## 2. Tech Stack

- Go `1.27.4` (`whatsapp-sticker-bot`)
- `go.mau.fi/whatsmeow` (WhatsApp Web Multi-Device client & App State Sync)
- `modernc.org/sqlite` (CGO-free SQLite session store)
- `google.golang.org/protobuf`
- `ffmpeg` / `ffprobe` (external host binaries; Termux paths auto-detected)

## 3. Repository Layout

```text
whatsapp_bot/
├── cmd/bot/main.go            # Entry point, CLI flags (--clean/--reset/--logout), startup logs, graceful shutdown
├── internal/
│   ├── bot/                   # Auth (QR/Pairing), whatsmeow client & adapter, command handler, sound sticker builder
│   ├── config/                # Env & .env config loader, defaults, stale tmp cleanup
│   ├── hygiene/               # seen_jids.json store, auto-archive, 24h bot-side deleteMessageForMe + clearChat + deleteChat
│   ├── media/                 # Args parser, image/video/sound sticker FFmpeg pipeline, nobg, EXIF injection, bounded worker pool
│   ├── monitor/               # Cross-platform RSS/Heap/CPU & queue structured diagnostics
│   ├── outbox/                # Centralized outgoing queue: per-chat FIFO, pacing, retry/backoff
│   ├── ratelimit/             # Sliding-window incoming rate limiter
│   └── scheduler/             # Bounded per-JID FIFO incoming scheduler
├── auth_info/                 # SQLite session store (gitignored)
├── data/seen_jids.json        # Persisted chat hygiene state
└── tmp/                       # Temporary conversion files (auto-cleaned on startup/shutdown)
```

## 4. Commands (DM Only)

- `.s [args]` — Static WebP sticker from image or first frame of video (`fit`, `bg`, `nobg`, `flip`, `rot`, `q`, `pack`, `author`).
- `.sv [args]` — Animated WebP sticker from video/GIF, <= 500 KB (`start`, `dur`, `fps`, `fit`, `speed`, `q`, `pack`, `author`).
- `.sa [args]` — Sound Sticker from video with audio or paired photo + audio/voice note, < 1 MB audio (`start`, `dur`, `vol`, `kb`, `speed`, `fx`, `pack`, `author`). Silent videos fall back to animated stickers.
- `/cancel` — Cancel pending photo/audio Sound Sticker pairing.
- `/help` — Show command menu.
- `/status` — Reply `ready`.

## 5. Chat Hygiene (`internal/hygiene`)

All App State mutations are serialized via `Manager.opMu` and retried once with a full sync on recoverable LTHash/conflict errors (`sendAppStateSafe`).

### Auto-Archive (`ArchiveChat` / `BuildArchiveChatPatch`)
- Triggered asynchronously on `RecordIncoming` when `!entry.Archived`.
- Uses `AltJIDResolver` (`LID <-> PN`) to send `regular_low` `archive` + `pin_v1=false` mutations to both the event JID and its alternate JID when available, matching whichever key the primary device indexes.
- Populates both `LastMessageTimestamp` and `LastSystemMessageTimestamp` via `newSyncActionMessageRange`.
- Queues into `pendingArchives` when offline, when app-state keys are not yet ready (after attempting `trySyncAppStateKeysLocked`), or when `sendAppStateSafe` fails.
- Periodically retried via `StartCleanupScheduler` calling `FlushPendingHygiene` (not only on connect/sync).

### Auto-Delete (`ClearExpiredChats` / `BuildDeleteMessageForMePatch` / `BuildAutoDeletePatch`)
- Runs after `EnsureAppStateKey` grace period, on `AppStateSyncComplete`, and on every `CleanupInterval` (default 30 min) when connected.
- Deletes expired tracked messages (`>= ChatRetention`, default 24h) via `IndexDeleteMessageForMe` (bot side only, `DeleteMedia: true`) in chunks of 50 mutations (25 messages when both LID+PN are targeted), preserving newer messages in active chats.
- When the chat is inactive (`>= 24h`), not yet marked `Deleted`, and has no remaining newer messages, sends `clearChat` (`1`, `1`) + `deleteChat` (`1`) for both target and alternate JID (`LID <-> PN`), then resets `Archived = false` and sets `Deleted = true` so future messages re-archive the reopened chat.
- Continues to `clearChat` + `deleteChat` even if a `deleteMessageForMe` chunk fails on the server, as long as the client remains connected and context is active.

## 6. Key Environment Variables

`AUTH_METHOD`, `PHONE_NUMBER`, `SESSION_DB_PATH`, `PACK_NAME`, `PACK_PUBLISHER`, `STICKER_FIT`, `REMBG_API_URL`, `REMBG_PATH`, `MEDIA_WORKERS`, `MEDIA_QUEUE_MAX_SIZE`, `FFMPEG_THREADS`, `MAX_MEDIA_SIZE_MB`, `MAX_MEDIA_DURATION_SECONDS`, `MAX_CHATS_PER_MINUTE`, `MAX_CONCURRENT_CHATS`, `INCOMING_QUEUE_MAX_SIZE`, `MESSAGE_SEND_DELAY_MS`, `MESSAGE_QUEUE_MAX_SIZE`, `MESSAGE_SEND_WORKERS`, `MESSAGE_MAX_RETRIES`, `RESOURCE_MONITOR_ENABLED`, `RESOURCE_LOG_INTERVAL_SECONDS`, `GO_MEMORY_LIMIT_MB`, `CHAT_RETENTION_HOURS`, `CLEANUP_INTERVAL_MINUTES`, `FFMPEG_PATH`, `FFPROBE_PATH`, `WA_LOG_LEVEL`.

## 7. Verification

```bash
go vet ./...
go test -count=1 ./internal/hygiene ./internal/bot ./cmd/bot
go build ./...
```
