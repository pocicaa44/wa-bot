# Project Context — WhatsApp Sticker Bot (Baileys / Node.js Reference)

## 1. Project Overview

- **Purpose:** Personal, always-on, zero-cost WhatsApp sticker bot that converts images and videos/GIFs into static or animated 512x512 WebP stickers with embedded WhatsApp sticker pack EXIF metadata.
- **Scope:** Private direct-message (1-on-1) chats only. Messages from self (`fromMe`), group chats (`@g.us`), and broadcasts (`status@broadcast`, `*@broadcast`) are ignored. No user allowlist is enforced.
- **Target Platform:** Node.js (CommonJS) across Linux, Windows, and Termux (explicit Termux `ffmpeg` path check in `lib/config.js`).
- **Current Status (Pre-Migration):** Beyond `AGENTS.md` Phase 1. Includes QR and Pairing Code auth, resilient Signal session reset, per-JID FIFO queue with bounded concurrency, sliding-window rate limiting, static image stickers, static first-frame video stickers, animated video/GIF stickers, EXIF pack metadata injection, auto-archive on first contact, proactive App State Sync key recovery, and 24-hour bot-side chat clearing.
- **Sound Stickers / Audio Stickers:** **Not present** in the existing Node.js/Baileys codebase. There are no audio sticker commands, no audio download/OGG-Opus conversion paths, and no `audioMessage` handling.

---

## 2. Existing Technology Stack

From `package.json`:

| Dependency / Tool | Version / Source | Role |
|---|---|---|
| Node.js | Runtime (CommonJS, no TS, no build step) | Application runtime |
| `@whiskeysockets/baileys` | `^6.7.19` | WhatsApp Web Multi-Device protocol client |
| `sharp` | `^0.33.5` | Static image auto-rotation, resizing to 512x512, and WebP encoding |
| `node-webpmux` | `^3.2.1` | Injecting WhatsApp sticker pack EXIF chunk into WebP buffers |
| `pino` | `^9.6.0` | Internal Baileys logger (configured with `level: 'silent'`) |
| `qrcode-terminal` | `^0.12.0` | Lazy-loaded terminal QR rendering when QR auth is chosen |
| `ffmpeg` | External host binary via `child_process.execFile` | Animated WebP and first-frame static WebP encoding from video/GIF |

---

## 3. Project Directory Structure

```text
whatsapp_bot/
├── index.js               # Main entry point (530 lines): socket lifecycle, auth, queue scheduler, rate limiter, command router, image stickers
├── package.json           # Dependencies and npm scripts (start, clean:auth)
├── package-lock.json      # npm lockfile
├── .gitignore             # Ignores node_modules/, auth_info/, logs/, .env, tmp/ (does NOT ignore data/)
├── AGENTS.md              # Repository rules, persona, coding standards, original phased spec
├── PRD.md                 # Product Requirements Document (Indonesian, v1.0, Confirmed)
├── PROJECT_CONTEXT.md     # This complete technical analysis
├── IMPLEMENTATION.md      # Migration specification (Baileys -> whatsmeow)
├── test-archive.js        # Untracked manual Baileys script testing chatModify({ archive: true })
├── lib/
│   ├── config.js          # Shared config object, logger, sleep, unwrapMessage, extractQuotedKey, addStickerMetadata (124 lines)
│   ├── videoSticker.js    # /vsticker parser, streaming video download, FFmpeg conversion, per-JID lock, reaction UX (353 lines)
│   └── chatHygiene.js     # seen_jids.json atomic persistence, auto-archive, proactive app-state key sync, 24h chat clear (461 lines)
├── data/
│   └── seen_jids.json     # Persisted JSON map of JID -> chat hygiene metadata (3 @lid entries currently present)
├── logs/
│   └── .gitkeep           # Placeholder (directory gitignored)
├── src/
│   └── .gitkeep           # Placeholder from original AGENTS.md Phase 1 layout
├── tmp/                   # Runtime temporary directory for FFmpeg video/WebP files (gitignored)
├── auth_info/             # Runtime Baileys multi-file auth directory (gitignored, not currently present)
└── node_modules/          # Installed npm dependencies (gitignored)
```

---

## 4. Application Architecture

- **Pattern:** Event-driven single-process monolith using flat functions across 4 JS files (`index.js`, `lib/config.js`, `lib/videoSticker.js`, `lib/chatHygiene.js`).
- **Concurrency Model:**
  - Incoming `messages.upsert` (`type === 'notify'`) pushes messages into per-JID FIFO queues (`jidQueues`).
  - `drainScheduler` spawns up to `config.maxConcurrentChats` (default `4`) concurrent async JID workers (`processJidQueue`), preserving strict FIFO ordering per JID while preventing head-of-line blocking across chats.
  - `lib/videoSticker.js` holds a secondary per-JID lock (`activeJidLocks`) so only one FFmpeg task runs per JID at a time.
  - Hygiene operations (`archiveChat`, `ensureAppStateKey`, `clearExpiredChats`) run asynchronously outside the command response critical path.
- **State Persistence:** File-based only:
  - `auth_info/` — Baileys multi-file credentials and Signal keys.
  - `data/seen_jids.json` — Debounced (1000 ms), atomic (`.tmp` write + `rename`) JSON map tracking JID activity, archive status, last clear timestamp, and compact last message reference.

---

## 5. Main Entry Points

- **`index.js`** (`npm start` / `node index.js`)
  - CLI flags: `--clean` or `--reset` wipes `config.sessionDir` (`./auth_info`) once before startup.
  - Invokes `ensureDirSync(config.tmpDir)` at module load and `startBot()` at bottom of file.
  - Registers `SIGINT`, `SIGTERM` (graceful shutdown), `uncaughtException`, and `unhandledRejection` (log-only, never crash) process handlers.
- **`package.json` scripts:**
  - `start`: `node index.js`
  - `clean:auth`: deletes `./auth_info` via inline `node -e`.
- **`test-archive.js`** (untracked standalone dev test): connects with `./auth_info`, checks `myAppStateKeyId`, runs `sock.chatModify({ archive: true, lastMessages: [] }, testJid)`, and exits.

---

## 6. Core Modules and Their Responsibilities

1. **`index.js`**
   - Auth method selection (QR vs Pairing Code), phone number prompt & `0 -> 62` normalization.
   - Baileys socket creation, `createRetryCache`, `createResilientSignalRepository` (auto-reset corrupt peer Signal session after 3 decryption failures), `creds.update` and `connection.update` handlers, exponential/linear reconnect backoff (`5s..60s`).
   - Per-JID FIFO queue scheduler (`enqueueMessage`, `drainScheduler`, `processJidQueue`) and global sliding-window rate limiter (`checkRateLimit`).
   - Message validation, read receipts, composing/paused presence, command routing (`/vsticker`, `/sticker`, `/stiker`, `/help`, `/status`, uncaptioned image hint, text fallback).
   - Static image download + `sharp` conversion (`convertToSticker`) + metadata injection + reply.
   - Graceful shutdown (`shutdown`).
2. **`lib/config.js`**
   - Centralized `config` object populated from environment variables with defaults.
   - Silenced `pino` logger, `sleep`, `getRandomDelay`, `ensureDirSync`.
   - Protocol helpers: `unwrapMessage`, `extractQuotedKey`.
   - Sticker EXIF injector: `addStickerMetadata` using pre-allocated 22-byte `WEBP_EXIF_HEADER` + `node-webpmux`.
3. **`lib/videoSticker.js`**
   - Command argument parsing and duration validation (`parseVStickerCommand`).
   - Streaming video download enforcing 16 MB limit (`downloadVideoToFile`).
   - FFmpeg execution wrapper with timeout/ENOENT handling (`runExecFile`).
   - Animated WebP encoding with `libwebp` + fallback + 2-pass size compression (`encodeAnimatedWebp`, `convertToVideoSticker`).
   - Static first-frame WebP extraction (`convertToStaticSticker`).
   - Unified video pipeline (`processVideoTask`) with per-JID lock, hourglass reaction (`\u23F3`) cleared in `finally`, EXIF metadata injection, and temp file cleanup.
4. **`lib/chatHygiene.js`**
   - Loading, normalizing (including legacy numeric format), debounced atomic saving, and flushing of `data/seen_jids.json`.
   - Recording incoming and outgoing compact message references.
   - Checking App State Sync key readiness (`hasAppStateKey`) and proactive key discovery/recovery (`ensureAppStateKey`, `collectRemoteAppStateKeyIds`).
   - Auto-archiving unarchived DM chats (`archiveChat`, `flushPendingHygiene`).
   - Periodic 24-hour bot-side chat clearing (`clearExpiredChats`, `startCleanupScheduler`, `stopCleanupScheduler`).

---

## 7. Important Functions and Methods

### `index.js`

| Function | Location | Responsibility | Inputs | Outputs | Dependencies |
|---|---|---|---|---|---|
| `createRetryCache` | `index.js:71-93` | In-memory TTL map for Baileys message retry counts | `ttlMs` (default 1h) | Cache object (`get`, `set`, `del`, `flushAll`) | None |
| `createResilientSignalRepository` | `index.js:97-122` | Wraps Signal repository to wipe corrupt peer session after `maxFailures` (3) consecutive decrypt errors | `auth`, `maxFailures=3` | Wrapped Signal repo | `DEFAULT_CONNECTION_CONFIG.makeSignalRepository`, `auth.keys.set` |
| `checkRateLimit` | `index.js:130-141` | Global 60s sliding-window rate limiter across all processed chats | None (reads `processedTimestamps`, `config.maxChatsPerMinute`) | `boolean` (`true` if allowed) | `config.maxChatsPerMinute` |
| `enqueueMessage` | `index.js:143-158` | Enqueues incoming message into per-JID FIFO queue and schedules worker | `sock`, `msg` | `void` | `jidQueues`, `pendingJids`, `drainScheduler` |
| `drainScheduler` | `index.js:160-169` | Launches up to `config.maxConcurrentChats` concurrent JID workers | `sock` | `void` | `activeWorkers`, `activeJids`, `processJidQueue` |
| `processJidQueue` | `index.js:171-193` | Drains a JID's FIFO queue sequentially, catching per-message errors | `sock`, `jid` | `Promise<void>` | `handleMessage`, `drainScheduler` |
| `setPresenceSafe` | `index.js:195-201` | Best-effort `composing`/`paused` presence update | `sock`, `jid`, `state` | `Promise<void>` | `sock.sendPresenceUpdate` |
| `sendTrackedReply` | `index.js:203-207` | Sends message (optionally quoting `quotedMsg`) and records outgoing message ref | `sock`, `jid`, `content`, `quotedMsg` | `Promise<WAMessage \| undefined>` | `sock.sendMessage`, `recordOutgoingMessage` |
| `convertToSticker` | `index.js:209-217` | Auto-rotates, resizes to `512x512` (`fit: 'fill'`), encodes WebP (`quality: 80`), adds EXIF | `buffer` (`Buffer`) | `Promise<Buffer>` | `sharp`, `addStickerMetadata`, `config` |
| `handleVStickerCommand` | `index.js:219-229` | Parses `/vsticker`, replies on syntax error, delegates to `handleVSticker` | `sock`, `msg`, `jid`, `rawText`, `content`, `quotedContent` | `Promise<WAMessage \| null>` | `parseVStickerCommand`, `handleVSticker`, `recordOutgoingMessage` |
| `handleImageSticker` | `index.js:231-261` | Downloads direct or quoted image, converts to WebP sticker, sends without quote; replies `'failed'` on error | `sock`, `msg`, `jid`, `content`, `quotedContent`, `quotedKey` | `Promise<WAMessage \| null>` | `downloadMediaMessage`, `convertToSticker`, `sendTrackedReply` |
| `handleStickerCommand` | `index.js:263-283` | Routes `/sticker` or `/stiker` to video first-frame, image sticker, or prompt reply | `sock`, `msg`, `jid`, `content`, `quotedContent`, `quotedKey` | `Promise<WAMessage \| null>` | `handleStaticStickerFromVideo`, `handleImageSticker`, `sendTrackedReply` |
| `handleMessage` | `index.js:285-353` | Core inbound message pipeline: filters, records, archives, rate-limits, marks read, sets presence, routes commands | `sock`, `msg` | `Promise<void>` | `unwrapMessage`, `extractQuotedKey`, `recordIncomingMessage`, `archiveChat`, `checkRateLimit`, handlers |
| `prompt` / `selectAuthMethod` / `getPhoneNumber` | `index.js:355-386` | Interactive stdin auth choice (`qr` default / `pairing`) and phone normalization (`0...` -> `62...`) | None / prompt string | `Promise<string>` | `readline`, `config` |
| `startBot` | `index.js:388-499` | Handles `--clean`/`--reset`, loads multi-file auth, recovers `me.id`, connects socket, binds `creds.update`, `connection.update`, `messages.upsert` | None | `Promise<void>` | Baileys, `qrcode-terminal`, `chatHygiene`, `enqueueMessage` |
| `shutdown` | `index.js:501-515` | Cancels app-state sync & cleanup scheduler, closes socket, saves creds, flushes `seen_jids.json`, exits `0` | `signal` (`string`) | `Promise<void>` | `chatHygiene`, `activeSock`, `saveCredsFn` |

### `lib/config.js`

| Function | Location | Responsibility | Inputs | Outputs | Dependencies |
|---|---|---|---|---|---|
| `sleep` | `lib/config.js:43-45` | Async delay | `ms` (`number`) | `Promise<void>` | `setTimeout` |
| `getRandomDelay` | `lib/config.js:47-49` | Inclusive random integer in `[min, max]` | `min`, `max` | `number` | `Math.random` |
| `ensureDirSync` | `lib/config.js:51-55` | Recursively creates directory if absent | `dirPath` | `void` | `fs` |
| `unwrapMessage` | `lib/config.js:57-69` | Iteratively unwraps `ephemeralMessage`, `viewOnceMessage`, `viewOnceMessageV2`, `documentWithCaptionMessage` | `msg` (proto message) | Unwrapped message or `null` | None |
| `extractQuotedKey` | `lib/config.js:71-88` | Builds Baileys message key for quoted message from `extendedTextMessage.contextInfo` | `msg`, `jid`, `botUserId` | `{ remoteJid, fromMe, id, participant }` or `null` | `unwrapMessage`, `jidNormalizedUser` |
| `addStickerMetadata` | `lib/config.js:90-113` | Injects WhatsApp JSON EXIF chunk (`sticker-pack-name`, `sticker-pack-publisher`) into WebP; falls back to raw buffer on error | `webpBuffer`, `packName`, `packPublisher` | `Promise<Buffer>` | `node-webpmux`, `WEBP_EXIF_HEADER` |

### `lib/videoSticker.js`

| Function | Location | Responsibility | Inputs | Outputs | Dependencies |
|---|---|---|---|---|---|
| `createUserError` | `lib/videoSticker.js:21-25` | Creates Error tagged with `err.isUserError = true` for user-safe replies | `message` | `Error` | None |
| `extractMediaMessage` | `lib/videoSticker.js:27-44` | Extracts `videoMessage` or `imageMessage` from unwrapped message (supports direct/quoted) | `msg`, `type` (`'video' \| 'image'`) | Media proto object or `null` | `unwrapMessage` |
| `runExecFile` | `lib/videoSticker.js:46-65` | Runs external binary with timeout and 10 MB output buffer; maps `ENOENT` and `SIGTERM`/killed to user errors | `command`, `args`, `timeoutMs` | `Promise<{ stdout, stderr }>` | `child_process.execFile` |
| `downloadVideoToFile` | `lib/videoSticker.js:67-148` | Checks `fileLength <= 16 MB`, streams media download to `targetPath` while enforcing 16 MB byte cap | `sock`, `msg`, `jid`, `videoMsg`, `targetPath` | `Promise<void>` | Baileys download helpers, `fs`, `config.maxVideoBytes` |
| `parseVStickerCommand` | `lib/videoSticker.js:150-174` | Parses `/vsticker [detik]`; default 10s, min 1s, >10s clamped to 10s with warning | `body` (`string`) | `{ valid, duration?, warning?, error? }` | None |
| `assertValidOutput` | `lib/videoSticker.js:176-185` | Verifies output file exists and size > 0 | `outputPath`, `failureMessage` | `Promise<number>` (bytes) | `fs.promises.stat` |
| `encodeAnimatedWebp` | `lib/videoSticker.js:187-222` | Runs FFmpeg `scale+crop 512x512`, `fps`, `libwebp` (`-compression_level 3`, `-lossless 0`, `-loop 0`, `-an`, `-vsync 0`), 90s timeout, fallback without `-c:v libwebp` if encoder missing | `inputPath`, `outputPath`, `duration`, `fps`, `qv` | `Promise<void>` | `runExecFile`, `config` |
| `convertToVideoSticker` | `lib/videoSticker.js:224-235` | Pass 1: `15 fps, q:v 60`; if `> 1 MB`, Pass 2: `10 fps, q:v 45`; errors if still `> 1 MB` | `inputPath`, `outputPath`, `duration` | `Promise<void>` | `encodeAnimatedWebp`, `assertValidOutput`, `config.maxStickerBytes` |
| `convertToStaticSticker` | `lib/videoSticker.js:237-247` | Extracts 1st frame (`-vframes 1`) center-cropped to `512x512`, 30s timeout | `inputPath`, `outputPath` | `Promise<void>` | `runExecFile`, `assertValidOutput` |
| `safeUnlink` | `lib/videoSticker.js:249-257` | Deletes temp file, ignoring `ENOENT` | `filePath` | `Promise<void>` | `fs.promises.unlink` |
| `setReactionSafe` | `lib/videoSticker.js:259-265` | Best-effort message reaction (`\u23F3` / `''`) | `sock`, `jid`, `key`, `text` | `Promise<void>` | `sock.sendMessage` |
| `processVideoTask` | `lib/videoSticker.js:267-337` | Shared video pipeline: validates quoted media, enforces `activeJidLocks`, sets hourglass reaction, sends duration warning, downloads, converts, injects EXIF, sends sticker (quoted), sends info message if static, cleans up temp files & reaction | `sock`, `msg`, `jid`, `quotedMsg`, `options` | `Promise<WAMessage \| null>` | All above + `addStickerMetadata` |
| `handleVSticker` / `handleStaticStickerFromVideo` | `lib/videoSticker.js:339-345` | Thin wrappers around `processVideoTask` (`isAnimated: true` / `false`) | `sock`, `msg`, `jid`, `quotedMsg`, (`duration`, `warning`) | `Promise<WAMessage \| null>` | `processVideoTask` |

### `lib/chatHygiene.js`

| Function | Location | Responsibility | Inputs | Outputs | Dependencies |
|---|---|---|---|---|---|
| `isExcludedJid` | `lib/chatHygiene.js:24-27` | Returns `true` for empty, `@g.us`, `status@broadcast`, `*@broadcast` | `jid` | `boolean` | None |
| `normalizeEntry` | `lib/chatHygiene.js:29-49` | Normalizes JSON entry (or legacy numeric timestamp) into `{ firstSeen, lastActivity, lastClearedAt, archived, lastMessage }` | `raw` | Normalized entry or `null` | None |
| `toUnixSeconds` | `lib/chatHygiene.js:51-59` | Converts number / protobuf Long / string to Unix seconds | `ts` | `number` | None |
| `compactMessageRef` | `lib/chatHygiene.js:61-74` | Extracts `{ key: { remoteJid, id, fromMe, participant? }, messageTimestamp }` | `jid`, `msg` | Compact ref or `null` | `toUnixSeconds` |
| `hasAppStateKey` | `lib/chatHygiene.js:76-96` | Verifies `creds.myAppStateKeyId` exists and is stored in `app-state-sync-key` | `sock`, `{ silent }` | `Promise<boolean>` | `sock.authState` |
| `writeStateFile` / `scheduleSave` / `flushSeenJids` | `lib/chatHygiene.js:98-147` | Debounced (1s) serialized atomic write (`seen_jids.json.tmp` -> `seen_jids.json`) | None | `Promise<void>` / `void` | `fs.promises`, `config` |
| `initSeenJids` | `lib/chatHygiene.js:149-168` | Loads `data/seen_jids.json` into in-memory `chatState` Map on connection open | None | `Promise<void>` | `fs.promises`, `normalizeEntry` |
| `recordIncomingMessage` | `lib/chatHygiene.js:170-192` | Upserts JID activity & `lastMessage`, schedules save, returns `true` if `!archived` | `jid`, `msg` | `boolean` (needsArchive) | `chatState`, `compactMessageRef`, `scheduleSave` |
| `recordOutgoingMessage` | `lib/chatHygiene.js:194-206` | Updates `lastActivity` and `lastMessage` for tracked JID | `jid`, `sentMsg` | `void` | `chatState`, `compactMessageRef`, `scheduleSave` |
| `archiveChat` | `lib/chatHygiene.js:208-232` | Calls `sock.chatModify({ archive: true, lastMessages }, jid)` or queues in `pendingArchives` if app-state key missing | `sock`, `jid`, `lastMsg` | `Promise<void>` | `hasAppStateKey`, `sock.chatModify` |
| `flushPendingHygiene` | `lib/chatHygiene.js:234-252` | Archives all unarchived/pending chats then calls `clearExpiredChats` | `sock` | `Promise<void>` | `archiveChat`, `clearExpiredChats` |
| `collectRemoteAppStateKeyIds` | `lib/chatHygiene.js:254-305` | Sends IQ `w:sync:app:state` across `ALL_WA_PATCH_NAMES` to discover key IDs used by server snapshots/patches | `sock` | `Promise<{ base64Ids, rawKeyIds }>` | `sock.query`, `extractSyncdPatches` |
| `ensureAppStateKey` / `cancelAppStateSync` | `lib/chatHygiene.js:307-382` | Waits 8s grace period after connect, checks local keystore, or relays `APP_STATE_SYNC_KEY_REQUEST` peer protocol message (retries once after 10s), then flushes hygiene | `sock`, `state`, `saveCreds` | `Promise<boolean>` | `collectRemoteAppStateKeyIds`, `sock.relayMessage`, `flushPendingHygiene` |
| `clearExpiredChats` | `lib/chatHygiene.js:384-421` | Calls `sock.chatModify({ clear: true, lastMessages }, jid)` for JIDs where `lastClearedAt < lastActivity` and `now - lastActivity >= 24h`, with 200-400 ms random pacing | `sock` | `Promise<number>` (clearedCount) | `hasAppStateKey`, `sock.chatModify`, `sleep` |
| `startCleanupScheduler` / `stopCleanupScheduler` | `lib/chatHygiene.js:423-442` | Runs `clearExpiredChats` on `config.cleanupIntervalMs` (default 30m) interval | `sock` | `void` | `setInterval`, `clearExpiredChats` |

---

## 8. WhatsApp Connection Lifecycle

1. **Startup (`startBot`):**
   - Optional `--clean`/`--reset` wipes `auth_info/`.
   - Loads `useMultiFileAuthState(config.sessionDir)`.
   - Recovers missing `state.creds.me.id` from `state.creds.signalIdentities[0].identifier.name`.
   - If `!registered && !account`, clears stale partial `me`/`pairingCode` and prompts for auth method (QR default vs Pairing Code) and phone number (if pairing).
2. **Socket Initialization (`makeWASocket`):**
   - Browser identity: `Browsers.ubuntu('Chrome')`.
   - `keepAliveIntervalMs: 30000`, `connectTimeoutMs: 60000`, `defaultQueryTimeoutMs: 60000`.
   - `markOnlineOnConnect: false`, `generateHighQualityLinkPreview: false`.
   - `syncFullHistory: false`, `shouldSyncHistoryMessage: ({ syncType }) => syncType !== FULL` (allows `INITIAL_BOOTSTRAP` & `RECENT` so app-state keys sync).
   - Custom `msgRetryCounterCache` (1h TTL) and `createResilientSignalRepository` (auto-reset session after 3 consecutive decrypt errors).
3. **On `connection === 'open'`:**
   - Resets `pairingRequested = false`, `reconnectAttempts = 0`.
   - Logs `Bot connected successfully.`.
   - Calls `await initSeenJids()`, fires `ensureAppStateKey(...)`, starts `startCleanupScheduler(sock)`.
4. **On `connection === 'close'`:**
   - Resets `pairingRequested = false`, calls `cancelAppStateSync()` and `stopCleanupScheduler()`.
   - Inspects `lastDisconnect.error.output.statusCode`.
   - If `statusCode !== DisconnectReason.loggedOut`: reconnects after `min(max(5000 * reconnectAttempts, 5000), 60000)` ms and increments `reconnectAttempts`.
   - If `loggedOut`: logs `Logged out. Perlu pairing ulang.` and stops reconnecting.
5. **Shutdown (`SIGINT`/`SIGTERM`):**
   - Cancels app-state sync, stops cleanup timer, closes socket, flushes creds & `seen_jids.json`, exits `0`.

---

## 9. Authentication and Session Management

- **Storage:** Multi-file JSON credentials and Signal keys in `./auth_info` (Baileys `useMultiFileAuthState` + `makeCacheableSignalKeyStore`).
- **Pairing Modes:**
  - Configured via `AUTH_METHOD` (`qr` or `pairing`) or interactive stdin prompt (`[1] QR Code (default) or [2] Pairing Code:`).
  - **QR Mode:** Prints terminal QR via `qrcode-terminal` (`{ small: true }`).
  - **Pairing Mode:** Reads `PHONE_NUMBER` env var or prompts stdin; strips non-digits; converts leading `0` to `62`; requests pairing code via `sock.requestPairingCode(phone)` and prints formatted as `XXXX-XXXX`.
- **Session Recovery:** Automatic Signal peer session reset on 3 consecutive decryption errors (`Bad MAC` / `SessionError`) so retry negotiates a fresh PreKey session.
- **Note on Migration:** Baileys `auth_info/` JSON files are **incompatible** with whatsmeow's SQLite `sqlstore` schema; a fresh device link (QR or Pairing Code) is required once when switching to whatsmeow. Existing `auth_info/` (if present) must never be deleted without reason/backup.

---

## 10. Message Processing Flow

1. `sock.ev.on('messages.upsert')` ignores any event where `type !== 'notify'`.
2. Each message is pushed via `enqueueMessage(sock, msg)` into `jidQueues.get(remoteJid)` and scheduled via `drainScheduler` (max `maxConcurrentChats = 4` concurrent JIDs; FIFO within each JID).
3. Inside `handleMessage(sock, msg)`:
   - Ignore if `!msg.message` or `msg.key.fromMe`.
   - Ignore if `!jid`, `jid.endsWith('@g.us')`, `jid === 'status@broadcast'`, or `jid.endsWith('@broadcast')`.
   - Call `recordIncomingMessage(jid, msg)`; if it returns `true` (`!archived`), fire `archiveChat(sock, jid, msg)` asynchronously.
   - `unwrapMessage(msg.message)` strips `ephemeralMessage`, `viewOnceMessage`, `viewOnceMessageV2`, `documentWithCaptionMessage`.
   - Global `checkRateLimit()` (default 20 msgs / 60s sliding window); if exceeded, logs and drops silently.
   - Marks message as read (`sock.readMessages([msg.key])`, fire-and-forget).
   - Extracts `rawText` from `conversation` || `extendedTextMessage.text` || `imageMessage.caption` || `videoMessage.caption`.
   - Normalizes `text = rawText.trim().toLowerCase()`.
   - Extracts `quotedContent = unwrapMessage(content.extendedTextMessage?.contextInfo?.quotedMessage)` and `quotedKey`.
   - If recognized command, sends `composing` presence before execution and `paused` in `finally`.

---

## 11. Command Execution Flow

Exact command matching and exact user-facing Indonesian responses:

| Trigger (`text`) | Handler | Exact User-Facing Responses |
|---|---|---|
| `text.startsWith('/vsticker')` | `handleVStickerCommand` -> `parseVStickerCommand` -> `handleVSticker` | - Invalid format: `Format salah. Gunakan: /vsticker atau /vsticker [detik]` (quoted)<br>- `< 1`s: `Durasi minimal 1 detik.` (quoted)<br>- `> 10`s: warning `Durasi maksimal 10 detik. Menggunakan 10 detik pertama.` (quoted), then proceeds with `10`s<br>- No media: `Balas sebuah video dengan perintah ini.` (quoted)<br>- Quoted/direct image: `/vsticker hanya untuk video. Untuk gambar, gunakan /sticker.` (quoted)<br>- Quoted text: `Balas sebuah video atau gambar dengan perintah ini.` (quoted)<br>- Other unsupported media: `Media tidak didukung. Kirim video.` (quoted)<br>- Concurrent video lock on same JID: `Tunggu, stiker sebelumnya sedang diproses.` (quoted)<br>- `> 16 MB`: `Video terlalu besar (maks 16MB).` (quoted)<br>- FFmpeg missing: `FFmpeg tidak ditemukan di sistem. Install ffmpeg atau atur FFMPEG_PATH.`<br>- Timeout: `Konversi timeout. Coba video yang lebih pendek.`<br>- Output still `> 1 MB` after retry: `Video terlalu besar untuk dijadikan stiker. Coba video yang lebih pendek.`<br>- Generic error: `Gagal membuat stiker video. Coba video lain.`<br>- Success: animated WebP sticker (quoted to trigger message) |
| `text === '/sticker' \|\| text === '/stiker'` | `handleStickerCommand` | - If quoted or direct video: extracts 1st frame via `handleStaticStickerFromVideo`, sends static WebP sticker (quoted), then sends info text `Stiker statis dibuat dari frame pertama video. Gunakan /vsticker untuk stiker bergerak.` (quoted). Generic error: `Gagal membuat stiker. Coba video lain.`<br>- If direct or quoted image: downloads, converts to WebP sticker, sends sticker (NOT quoted). On error: replies `failed` (quoted).<br>- If neither image nor video: `Balas sebuah video atau gambar dengan perintah ini.` (quoted) |
| `text === '/help'` | `handleMessage` | Exact `HELP_MESSAGE` (quoted):<br>`*WHATSAPP STICKER BOT*`<br>`─────────────────────`<br>`Ubah gambar dan video menjadi stiker WhatsApp secara otomatis.`<br><br>`*PERINTAH UTAMA*`<br>`• */sticker* (atau */stiker*)`<br>`  Kirim atau balas gambar untuk stiker statis, atau balas video untuk stiker dari frame pertama.`<br><br>`• */vsticker* \`[detik]\``<br>`  Balas video/GIF untuk stiker bergerak.`<br>`  _Durasi: 1-10 detik (default 10 detik), maks 16 MB._`<br><br>`*UTILITAS*`<br>`• */help* — Tampilkan menu bantuan ini.`<br>`• */status* — Cek status kesiapan bot.` |
| `text === '/status'` | `handleMessage` | `ready` (quoted) |
| Non-command with `content.imageMessage` | `handleMessage` | `Kirim gambar dengan caption /sticker untuk membuat stiker, atau gunakan /help untuk melihat bantuan.` (quoted) |
| Non-command with `rawText` (non-empty) | `handleMessage` | `Maaf saya tidak mengerti, gunakan \`/help\` untuk melihat bantuan.` (quoted) |
| Non-command without image or text (e.g., audio, sticker, bare video without caption) | `handleMessage` | Ignored silently |

---

## 12. Media Processing Flow

### Static Image Sticker (`index.js:convertToSticker`)
1. Download direct or quoted `imageMessage` to memory buffer.
2. `sharp(buffer).rotate().resize(512, 512, { fit: 'fill' }).webp({ quality: 80 }).toBuffer()`.
   - **Note on fit mode discrepancy:** Existing `index.js` uses `fit: 'fill'` (stretches non-square images), whereas both `AGENTS.md` and `PRD.md` (FR-006, Acceptance Criteria #2, Section 14) specify `contain` with transparent background `{ r: 0, g: 0, b: 0, alpha: 0 }`. See Section 18 & 19.
3. Inject WhatsApp EXIF metadata via `addStickerMetadata` (`packName`, `packPublisher`).
4. Send as sticker message (unquoted).

### Animated Video/GIF Sticker (`lib/videoSticker.js`)
1. Validate `fileLength <= 16 MB`, stream download to `tmp/vsticker_in_<stamp>.mp4` with streaming byte cap `<= 16 MB`.
2. Set `\u23F3` reaction on trigger message.
3. Pass 1 FFmpeg (`timeout: 90s`):
   - `-y -i <in> -t <duration> -vf scale=512:512:force_original_aspect_ratio=increase,crop=512:512,fps=15 -c:v libwebp -lossless 0 -compression_level 3 -q:v 60 -loop 0 -an -vsync 0 <out>`
   - Fallback without `-c:v libwebp` flags if encoder missing.
4. Check `stat.size > 0`. If `size > 1 MB` (`1048576` bytes), Pass 2 FFmpeg (`fps=10`, `q:v=45`). If still `> 1 MB`, fail with user error.
5. Read WebP, inject EXIF via `addStickerMetadata`, send as sticker (quoted).
6. In `finally`: release per-JID lock, clear reaction (`''`), delete temp input & output files.

### Static Sticker from Video (`lib/videoSticker.js:convertToStaticSticker`)
1. Download video to `tmp/vsticker_static_in_<stamp>.mp4` (same 16 MB cap).
2. FFmpeg (`timeout: 30s`):
   - `-y -i <in> -vframes 1 -vf scale=512:512:force_original_aspect_ratio=increase,crop=512:512 <out>`
3. Inject EXIF via `addStickerMetadata`, send sticker (quoted), send info follow-up text (quoted), clean up temp files and reaction.

### Sticker EXIF Binary Format (`lib/config.js`)
- 22-byte little-endian TIFF header (`II*\0`, IFD0 offset `8`, 1 tag `0x5741` `"AW"`, type `7` undefined, count = `uint32le(len(json))` at byte offset 14, data offset `0x16` = 22):
  `49 49 2A 00 08 00 00 00 01 00 41 57 07 00 <len:4 LE> 16 00 00 00`
- Immediately followed by UTF-8 JSON: `{"sticker-pack-name":"<packName>","sticker-pack-publisher":"<packPublisher>"}`.
- Inserted into WebP container as an `EXIF` RIFF chunk (upgrading simple `VP8 ` / `VP8L` to extended `VP8X` with EXIF flag `0x08` set if necessary).

---

## 13. Database Architecture

- **No SQL/NoSQL database** in the Node.js implementation.
- **Session Store:** `auth_info/` directory (multi-file JSON files managed by Baileys).
- **Chat Hygiene State:** `data/seen_jids.json` — flat JSON object mapping JID string (including `@lid` and `@s.whatsapp.net`) to:
  ```json
  {
    "firstSeen": 1795854312204,
    "lastActivity": 1795855643218,
    "lastClearedAt": 0,
    "archived": true,
    "lastMessage": {
      "key": {
        "remoteJid": "110686206173189@lid",
        "id": "3EB0C6F2B22653F4CD176A",
        "fromMe": true
      },
      "messageTimestamp": 1795855642
    }
  }
  ```
- **Current Data Preserved:** `data/seen_jids.json` currently contains 3 `@lid` entries and must be preserved and read compatibly by the Go implementation.

---

## 14. Environment Variables and Configuration

| Env Var | Default | Type | Used By |
|---|---|---|---|
| `AUTH_METHOD` | `""` (interactive prompt; default QR) | `qr` \| `pairing` | `index.js` |
| `PHONE_NUMBER` | `""` (interactive prompt if pairing) | string | `index.js` |
| `PACK_NAME` | `"sm1"` | string | `lib/config.js` |
| `PACK_PUBLISHER` | `"@imagoodppl"` | string | `lib/config.js` |
| `MAX_CHATS_PER_MINUTE` | `20` | number | `index.js` |
| `MAX_CONCURRENT_CHATS` | `4` | number | `index.js` |
| `CHAT_RETENTION_HOURS` | `24` | number (hours -> ms) | `lib/chatHygiene.js` |
| `CLEANUP_INTERVAL_MINUTES` | `30` | number (minutes -> ms) | `lib/chatHygiene.js` |
| `FFMPEG_PATH` | `/data/data/com.termux/files/usr/bin/ffmpeg` if exists, else `ffmpeg` | path/string | `lib/videoSticker.js` |

Hardcoded constants: `stickerSize = 512`, `stickerQuality = 80`, `maxVideoBytes = 16 * 1024 * 1024` (16 MB), `maxStickerBytes = 1024 * 1024` (1 MB), `sessionDir = ./auth_info`, `dataDir = ./data`, `tmpDir = ./tmp`, `seenJidsFile = ./data/seen_jids.json`.

---

## 15. External Dependencies and Integrations

- **WhatsApp Servers (Web Multi-Device):** Real-time WebSocket connection, Noise/Signal encryption, media CDN upload/download, App State Sync (for chat archive and clear).
- **Host FFmpeg binary:** Required for `/vsticker` (animated WebP) and `/sticker` on videos (first frame). In Go migration, also usable for static image conversion or paired with Go decoders.

---

## 16. Error Handling and Logging

- **Logging:** `pino` silenced for Baileys noise; application logs via `console.log`, `console.warn`, `console.error` with prefixes (`[Auth]`, `[Signal]`, `[Queue]`, `[RateLimit]`, `[vsticker]`, `[Hygiene]`, `[Privacy]`). No emoji in logs or code (note: WhatsApp reaction uses `\u23F3` hourglass emoji for UX).
- **Error Isolation:**
  - Per-message errors caught in `processJidQueue`; never crash the bot.
  - `uncaughtException` and `unhandledRejection` logged without exiting.
  - User-facing errors in video pipeline distinguished via `err.isUserError = true` so internal FFmpeg stderr is never leaked to users.
  - Presence and reaction failures are swallowed silently (`non-fatal`).
  - EXIF metadata injection failure falls back to returning the raw WebP buffer.

---

## 17. Existing Features and Their Behavior

1. **QR Code & Pairing Code Linking** (`--clean` / `--reset`, `AUTH_METHOD`, `PHONE_NUMBER`, `0 -> 62` normalization).
2. **Auto-Reconnect** with backoff (`5s`..`60s`) on all disconnects except `loggedOut`.
3. **DM-Only Filtering** (ignores `fromMe`, `@g.us`, `status@broadcast`, `*@broadcast`).
4. **Per-JID FIFO Queue + Max 4 Concurrent Chats + 20 msg/min Global Sliding-Window Rate Limit**.
5. **Read Receipts & Typing Presence (`composing` / `paused`)** around commands.
6. **Static Image Sticker (`/sticker`, `/stiker`)** from direct caption or quoted image, with EXIF pack metadata.
7. **Static First-Frame Video Sticker (`/sticker`, `/stiker`)** from direct caption or quoted video, with EXIF metadata and follow-up tip.
8. **Animated Video/GIF Sticker (`/vsticker [1-10]`)** from direct caption or quoted video, with 16 MB input cap, 1 MB output cap (2-pass FFmpeg compression), hourglass reaction, per-JID video lock, EXIF metadata, and temp cleanup.
9. **Utility Commands (`/help`, `/status`)**, uncaptioned image hint, and text fallback.
10. **Auto-Archive First Contact** (asynchronous, waits for App State Sync readiness).
11. **24-Hour Periodic Bot-Side Chat Clear** (runs on sync + every 30 min, 200-400 ms pacing, preserves user-side history).

---

## 18. Known Limitations and Technical Debt

1. **Image Fit Mode Mismatch (`fill` vs `contain`):** `index.js:212` uses `sharp(...).resize(512, 512, { fit: 'fill' })` (stretching), whereas `AGENTS.md` and `PRD.md` (FR-006, Section 14) specify `contain` with transparent padding.
2. **Global vs Per-User Rate Limit:** `PRD.md` describes rate limiting as "per pengguna" (per user), but `index.js:128-141` implements a single global `processedTimestamps` array across all JIDs.
3. **App-State Sync Fragility in Baileys:** `lib/chatHygiene.js` required custom raw IQ queries (`w:sync:app:state`) and manual `APP_STATE_SYNC_KEY_REQUEST` relay workarounds because Baileys sometimes lacked `myAppStateKeyId` on reconnect.
4. **Signal Session Corruption Workaround:** `index.js:97-122` wraps Baileys' Signal repository to reset sessions after 3 decrypt errors.
5. **`.gitignore` omits `data/`:** `data/seen_jids.json` is untracked rather than gitignored.
6. **No Automated Tests:** `package.json` has no test suite; only an untracked manual `test-archive.js`.
7. **Inconsistent Quoting:** Image stickers (`index.js:251`) are sent *without* quoting the triggering message, whereas video stickers (`lib/videoSticker.js:313`) and text replies *are* quoted.

---

## 19. Critical Implementation Details to Preserve During Migration

1. **Exact Command Names, Aliases, and Indonesian Messages:** All command triggers (`/sticker`, `/stiker`, `/vsticker [detik]`, `/help`, `/status`) and every user-facing response string, warning, and error message must match verbatim.
2. **Media Unwrapping:** Must unwrap ephemeral, view-once (v1 & v2), and document-with-caption wrappers for both incoming and quoted messages.
3. **Sticker EXIF Pack Metadata:** Exact 22-byte TIFF/EXIF header (`0x5741` tag) + JSON `{"sticker-pack-name":...,"sticker-pack-publisher":...}` embedded as an `EXIF` chunk inside WebP (`VP8X` extended format when required) so WhatsApp displays pack name and publisher for both static and animated stickers.
4. **Video Processing Constraints:** 16 MB max input enforced during download, 1-10s duration parsing (decimal supported, `<1` error, `>10` clamped to 10 with warning), 512x512 center-crop, Pass 1 (`15 fps, q:v 60`) -> Pass 2 (`10 fps, q:v 45`) if `> 1 MB`, 90s animated / 30s static FFmpeg timeout, fallback without `-c:v libwebp`, hourglass reaction (`\u23F3`) cleared in `finally`, guaranteed temp file cleanup.
5. **Image Sticker Processing:** Auto-orient EXIF rotation, 512x512 WebP (`quality: 80`), EXIF pack metadata. (Note: preserve existing `fit: 'fill'` vs `PRD.md` `contain` carefully — in `IMPLEMENTATION.md` Phase 4, preserve observable behavior of the existing codebase, which is documented explicitly in the migration mapping.)
6. **Chat Hygiene Compatibility:** Read and write the exact `data/seen_jids.json` JSON schema so existing `@lid` entries are preserved seamlessly; auto-archive new chats asynchronously; clear chats inactive `>= 24h` on bot side only every 30 min with 200-400 ms pacing.
7. **All Environment Variables & CLI Flags:** Preserve `AUTH_METHOD`, `PHONE_NUMBER`, `PACK_NAME`, `PACK_PUBLISHER`, `MAX_CHATS_PER_MINUTE`, `MAX_CONCURRENT_CHATS`, `CHAT_RETENTION_HOURS`, `CLEANUP_INTERVAL_MINUTES`, `FFMPEG_PATH`, and `--clean` / `--reset` flags.
8. **Concurrency & Stability:** Per-JID FIFO ordering, max 4 concurrent chats, per-JID video processing lock, 20 msg/min rate limit, graceful shutdown flushing state, never crashing on handler errors.
