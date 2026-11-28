# Project Context — WhatsApp Sticker Bot

## 1. Project Overview

- **Purpose:** Personal, single-user WhatsApp sticker bot that converts images and videos into static or animated WebP stickers with embedded pack metadata.
- **Target Platform:** Node.js (CommonJS) on Linux/Windows/Termux (explicit Termux `ffmpeg` path fallback exists in `lib/config.js`).
- **Scope:** Private direct-message chats only. Group chats (`@g.us`) and broadcasts (`status@broadcast`, `@broadcast`) are ignored.
- **Current Status:** Beyond `AGENTS.md` Phase 1. Core image stickers, animated video stickers, static-from-video stickers, sticker EXIF metadata, per-JID concurrency, rate limiting, and bot-side chat hygiene (auto-archive, 24h chat clear) are implemented.

### Documentation vs. Implementation Discrepancies (`AGENTS.md`)

- **Directory layout:** `AGENTS.md` specifies `src/` and `logs/`; actual codebase uses `lib/` (`lib/config.js`, `lib/videoSticker.js`, `lib/chatHygiene.js`) and creates `tmp/` and `data/` at runtime.
- **Auth method:** `AGENTS.md` specifies pairing-code-only (no QR); `index.js` prompts interactively for `[1] QR Code (default)` or `[2] Pairing Code` (or reads `AUTH_METHOD`).
- **Image resize fit:** `AGENTS.md` specifies `fit: 'contain'` with transparent background; `index.js` (`convertToSticker`) uses `fit: 'fill'`.
- **Phase 2+ features:** Video stickers, sticker metadata, and command handling are listed as pending in `AGENTS.md` but are already implemented in `index.js` and `lib/videoSticker.js`.

---

## 2. Technology Stack

- **Runtime:** Node.js (CommonJS, no TypeScript, no build step).
- **WhatsApp Client:** `@whiskeysockets/baileys` (`^6.7.19`)
- **Image Processing:** `sharp` (`^0.33.5`)
- **Video Processing:** External `ffmpeg` binary invoked via `child_process.execFile` (not an npm dependency; must be installed on host).
- **Sticker Metadata (EXIF):** `node-webpmux` (`^3.2.1`)
- **Logging:** `pino` (`^9.6.0`, configured at `level: 'silent'` for Baileys internal logger; `console.*` used for application logs).
- **Terminal QR Rendering:** `qrcode-terminal` (`^0.12.0`, lazy-loaded only when QR auth is selected).

---

## 3. Project Structure

```text
whatsapp_bot/
├── index.js               # Entry point: Baileys socket, auth/reconnect, per-JID scheduler, rate limit, commands, image stickers
├── package.json           # Dependencies and npm scripts (start, clean:auth)
├── .gitignore             # Ignores node_modules/, auth_info/, logs/, .env, tmp/
├── AGENTS.md              # Project rules, persona, technical constraints, phased plan
├── PROJECT_CONTEXT.md     # This technical reference
├── lib/
│   ├── config.js          # Shared config, logger, message unwrapping, quoted-key extraction, EXIF metadata helper
│   ├── videoSticker.js    # /vsticker parsing, async stream download, ffmpeg WebP conversion, per-JID lock
│   └── chatHygiene.js     # Chat state (seen_jids.json), auto-archive, proactive app-state sync, 24h bot-side chat clear scheduler
├── auth_info/             # Runtime: Baileys multi-file auth credentials (gitignored)
├── data/
│   └── seen_jids.json     # Runtime: Persisted map of JID -> { firstSeen, lastActivity, lastClearedAt, lastMessage }
└── tmp/                   # Runtime: Temporary video/WebP files during ffmpeg processing (gitignored)
```

---

## 4. Architecture Overview

- **Pattern:** Event-driven monolith with per-JID FIFO queues and bounded cross-chat concurrency (`maxConcurrentChats: 4`).
- **Concurrency Model:**
  - `messages.upsert` (`type === 'notify'`) enqueues messages per JID (`jidQueues`), ensuring strict FIFO order per chat while allowing independent chats to run concurrently.
  - `lib/videoSticker.js` enforces an additional per-JID lock (`activeJidLocks`) for FFmpeg tasks.
  - Post-response hygiene (`archiveChat`) runs asynchronously without blocking command latency; automatic message deletion uses 24h bot-side `clearChat` only.
- **State Persistence:** File-based only (`auth_info/` for Baileys session, `data/seen_jids.json` with debounced atomic `.tmp` + `rename` writes).

---

## 5. Core Components and Modules

### `lib/config.js`
- **Configuration (`config`):** Centralizes `authMethod`, `phoneNumber`, `sessionDir`, `dataDir`, `tmpDir`, `seenJidsFile`, `stickerQuality` (`80`), `stickerSize` (`512`), `packName` (`'sm1'`), `packPublisher` (`'@imagoodppl'`), `maxChatsPerMinute` (`20`), `maxConcurrentChats` (`4`), `maxVideoBytes` (16 MB), `maxStickerBytes` (1 MB), `chatRetentionMs` (24h), `cleanupIntervalMs` (30m), and `ffmpegPath`.
- **Shared Helpers:** `logger`, `sleep`, `getRandomDelay`, `ensureDirSync`, iterative `unwrapMessage`, `extractQuotedKey`, and `addStickerMetadata` (pre-allocated static EXIF header).

### `index.js`
- **Connection & Auth (`startBot`, `createResilientSignalRepository`):** Supports `--clean` / `--reset` CLI flags to wipe `auth_info/`. Handles `creds.update` and `connection.update` (QR/pairing code, reconnect backoff `5s..60s` on non-`loggedOut` disconnects). Wraps `DEFAULT_CONNECTION_CONFIG.makeSignalRepository` to auto-reset a peer's Signal session after 3 consecutive decryption failures (`Bad MAC` / `SessionError`) so Baileys retry negotiates a fresh PreKey session.
- **Per-JID Scheduler (`enqueueMessage`, `drainScheduler`, `processJidQueue`):** Runs up to `maxConcurrentChats` chats concurrently without cross-chat head-of-line blocking.
- **Message Pipeline (`handleMessage`):**
  - Guards: ignores empty messages, `fromMe`, groups (`@g.us`), broadcasts.
  - Records incoming message (`recordIncomingMessage`), triggers `archiveChat` if not yet archived, enforces `checkRateLimit`, marks read.
  - Routes `/vsticker`, `/sticker` / `/stiker`, `/help`, `/status`, image-without-caption hint, and text fallback.
- **Lifecycle:** `SIGINT` / `SIGTERM` handlers stop the cleanup timer and flush `seen_jids.json`.

### `lib/videoSticker.js`
- **Command Parsing (`parseVStickerCommand`):** Validates `/vsticker [detik]`. Default `10`s, minimum `1`s, caps `>10`s to `10`s with a warning.
- **Media Download (`downloadVideoToFile`):** Async stream download enforcing 16 MB limit to `tmp/`.
- **FFmpeg Conversion (`encodeAnimatedWebp`, `convertToVideoSticker`, `convertToStaticSticker`):**
  - Animated: `scale=512:512:force_original_aspect_ratio=increase,crop=512:512`, `libwebp` (`-compression_level 3`, `fps=15, q:v=60`, 90s timeout), encoder fallback if `libwebp` unavailable, retry at `fps=10, q:v=45` if output `> 1 MB`.
  - Static from video: extracts 1 frame (`-vframes 1`, 30s timeout).
- **Unified Pipeline (`processVideoTask`):** Shared handler for `/vsticker` and `/sticker` (video) using `fs.promises`, returning the last sent message for activity tracking.

### `lib/chatHygiene.js`
- **State Persistence (`initSeenJids`, `flushSeenJids`, `scheduleSave`):** Normalizes legacy numeric timestamps and persists `chatState` atomically with 1s debounce.
- **Proactive App-State Key Sync (`ensureAppStateKey`, `collectRemoteAppStateKeyIds`, `flushPendingHygiene`):** Keeps `INITIAL_BOOTSTRAP` / `RECENT` history sync enabled (skipping only `FULL`) so WhatsApp delivers `APP_STATE_SYNC_KEY_SHARE` and runs `doAppStateSync()` naturally without Signal session races. After an 8s grace window, if `myAppStateKeyId` is still missing, `ensureAppStateKey` queries `w:sync:app:state` across `ALL_WA_PATCH_NAMES`, recovers from local `app-state-sync-key` if present, or relays an `APP_STATE_SYNC_KEY_REQUEST` peer message to the primary phone. Once `myAppStateKeyId` is ready, `flushPendingHygiene` archives any unarchived chats and runs `clearExpiredChats`.
- **24-Hour Bot-Side Chat Clear (`clearExpiredChats`, `startCleanupScheduler`, `stopCleanupScheduler`):** Runs when `myAppStateKeyId` syncs and periodically every 30 minutes (`CLEANUP_INTERVAL_MINUTES`) to call `sock.chatModify({ clear: true, lastMessages })` on chats inactive for `>= 24` hours (`CHAT_RETENTION_HOURS`). Chats `< 24h` stay intact; clearing only applies to the bot account while the user retains their chat history.

---

## 6. Feature Implementation Map

| Feature | Status | Location | Notes |
|---|---|---|---|
| Pairing Code & QR Auth | Complete | `index.js` (`startBot`, `selectAuthMethod`, `getPhoneNumber`) | Controlled by `AUTH_METHOD` or stdin prompt |
| Auto-Reconnect | Complete | `index.js` (`connection.update`) | Reconnects on all close reasons except `DisconnectReason.loggedOut` |
| Static Image Sticker (`/sticker` / `/stiker`) | Complete | `index.js` (`handleStickerCommand`, `convertToSticker`) | Supports direct image caption or quoted image |
| Static Sticker from Video (`/sticker`) | Complete | `lib/videoSticker.js` (`handleStaticStickerFromVideo`) | Extracts first frame via `ffmpeg` |
| Animated Video Sticker (`/vsticker [sec]`) | Complete | `lib/videoSticker.js` (`handleVSticker`, `convertToVideoSticker`) | Max 16 MB input, 1–10s duration, <=1 MB WebP output |
| Sticker Pack EXIF Metadata | Complete | `lib/config.js` (`addStickerMetadata`) | Shared across image and video pipelines |
| Help & Status Commands (`/help`, `/status`) | Complete | `index.js` (`HELP_MESSAGE`, `handleMessage`) | Formatted WhatsApp markdown menu without emoji |
| Sliding-Window Rate Limit | Complete | `index.js` (`checkRateLimit`) | 20 chats/min default; silently drops excess |
| Auto-Archive First Contact | Complete | `lib/chatHygiene.js` (`archiveChat`) | Retries until `archived: true`; depends on `myAppStateKeyId` |
| 24-Hour Periodic Chat Clear (Bot-Side) | Complete | `lib/chatHygiene.js` (`clearExpiredChats`, `startCleanupScheduler`) | Clears chats inactive >=24h via `chatModify({ clear: true })`; user keeps history |

---

## 7. Data Flow and Integrations

1. **Inbound:** Baileys `messages.upsert` (`notify`) -> `enqueueMessage` (per-JID queue) -> `drainScheduler` -> `handleMessage`.
2. **Hygiene (pre-command):** `recordIncomingMessage(jid, msg)` -> if not yet archived, async `archiveChat(sock, jid, msg)`.
3. **Media Conversion:**
   - Image: `downloadMediaMessage` (buffer) -> `sharp` -> `addStickerMetadata` -> `sendTrackedReply({ sticker })`.
   - Video: `downloadVideoToFile` (stream -> `tmp/`) -> `execFile(ffmpeg)` -> `fsp.readFile` -> `addStickerMetadata` -> `sock.sendMessage({ sticker })` -> `recordOutgoingMessage` -> async `fsp.unlink` `tmp/` files.
4. **Hygiene (24h sweep):** `flushPendingHygiene` & periodic `clearExpiredChats` invoke `sock.chatModify({ clear: true, lastMessages })` for chats exceeding `chatRetentionMs` (24h) on the bot account only.

---

## 8. Database Overview

Not applicable. No SQL/NoSQL database is used. Persistence is limited to:
- `auth_info/` — Baileys multi-file JSON credential and signal key store.
- `data/seen_jids.json` — JSON map of JID to `{ firstSeen, lastActivity, lastClearedAt, lastMessage }`.

---

## 9. Authentication and Authorization

- **Session Auth:** Baileys `useMultiFileAuthState('./auth_info')` with `makeCacheableSignalKeyStore`.
- **Linking:** If `creds.registered` and `creds.account` are both falsy, prompts for QR or Pairing Code (or uses `AUTH_METHOD` / `PHONE_NUMBER` env vars; normalizes leading `0` to `62`).
- **Authorization:** Single-user/personal scope; no user allowlist. Only `fromMe`, group JIDs, and broadcast JIDs are filtered out.

---

## 10. Development Conventions

- **Language/Module System:** CommonJS (`require` / `module.exports`), plain JS.
- **Error Handling:** User-facing errors use `createUserError` (`err.isUserError = true`) in `lib/videoSticker.js`; process never exits on handler errors.
- **Presence & Latency:** Uses live `'composing'` / `'paused'` presence updates around command execution without artificial blocking sleeps; hygiene runs asynchronously post-reply.
- **Logging:** `pino` silenced for Baileys; `console.log` / `console.warn` / `console.error` for bot events (no emoji in code or logs).

---

## 11. Build, Run, and Test Instructions

- **Prerequisites:** Node.js LTS, `ffmpeg` on `PATH` (or `FFMPEG_PATH` env var / Termux path) for video stickers.
- **Install:** `npm install`
- **Run:** `npm start` (or `node index.js`)
- **Reset Auth:** `npm run clean:auth` or `node index.js --clean` / `--reset`
- **Optional Env Vars:** `AUTH_METHOD` (`qr` | `pairing`), `PHONE_NUMBER`, `PACK_NAME`, `PACK_PUBLISHER`, `MAX_CHATS_PER_MINUTE`, `MAX_CONCURRENT_CHATS`, `CHAT_RETENTION_HOURS`, `CLEANUP_INTERVAL_MINUTES`, `FFMPEG_PATH`.
- **Tests:** None configured in `package.json`.

---

## 12. Known Issues and Technical Limitations

1. **Crop vs. Contain/Pad Behavior:**
   - `index.js` uses `fit: 'fill'` (stretches non-square images to `512x512`) instead of `AGENTS.md`'s `fit: 'contain'` with transparent padding.
   - `lib/videoSticker.js` uses `force_original_aspect_ratio=increase,crop=512:512` (center-crops non-square videos).
2. **App-State Dependency:** `archiveChat` and `clearExpiredChats` depend on WhatsApp syncing `myAppStateKeyId` (`ensureAppStateKey` / `flushPendingHygiene`).
3. **Unlisted `data/` in `.gitignore`:** `.gitignore` ignores `auth_info/`, `logs/`, `.env`, `tmp/`, `node_modules/`, but does not ignore `data/` (`data/seen_jids.json`).

---

## 13. Important File References

- `index.js` — Main entry, socket lifecycle, auth, per-JID scheduler, rate limiter, command router, static image sticker conversion.
- `lib/config.js` — Centralized config and shared utilities (`unwrapMessage`, `extractQuotedKey`, `addStickerMetadata`).
- `lib/videoSticker.js` — Video/GIF sticker pipeline and `ffmpeg` wrapper.
- `lib/chatHygiene.js` — `seen_jids.json` persistence, auto-archive, proactive app-state sync, and 24h bot-side `clearChat` scheduler.
- `package.json` — Dependencies and npm scripts.
- `.gitignore` — Ignored runtime/secret paths.
- `AGENTS.md` — Authoritative coding standards and constraints.

---

## 14. Development Guidelines for Future Tasks

- Follow `AGENTS.md`: CommonJS only, minimal files/dependencies, flat functions, no classes/frameworks, no emoji in code or logs.
- Never commit or delete `auth_info/` in automated tasks.
- Clarify with the user before changing `fit: 'fill'` or video `crop=512:512` behavior, as current output differs from `AGENTS.md` (`fit: 'contain'`).
- Add `data/` to `.gitignore` if `seen_jids.json` should remain local-only.
