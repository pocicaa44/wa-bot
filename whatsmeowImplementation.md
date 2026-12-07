# whatsmeow Implementation Guide — Go Migration Reference

Primary reference: `https://github.com/tulir/whatsmeow.git` (inspected commit `f9f3b1a`, Go toolchain `1.27.4`, `go.mau.fi/whatsmeow` latest) and `https://pkg.go.dev/go.mau.fi/whatsmeow`.

---

## 1. whatsmeow Overview

`go.mau.fi/whatsmeow` is a pure-Go implementation of the WhatsApp Web Multi-Device protocol. It handles Noise transport, Signal E2EE session management, QR and phone-number pairing, media encryption/decryption (HKDF + AES-CBC + HMAC-SHA256), App State Sync (LTHash + Syncd patches), and automatic WebSocket reconnection.

Unlike Baileys (`@whiskeysockets/baileys`), `whatsmeow`:
- Uses a SQL-backed device store (`store/sqlstore`) instead of multi-file JSON directories.
- Handles Signal session retries, PreKey rotation, and App State Sync key requests internally (`Client.requestMissingAppStateKeys`).
- Uses strongly typed protobuf structs (`proto/waE2E`, `proto/waCommon`, `proto/waSyncAction`) generated via `google.golang.org/protobuf`.
- Does **not** require CGO when paired with a pure-Go SQLite driver (`modernc.org/sqlite`).

---

## 2. Required Go Dependencies

Verified minimal dependency set (`CGO_ENABLED=0` compatible on Windows/Linux/macOS):

| Module | Purpose | CGO Required |
|---|---|---|
| `go.mau.fi/whatsmeow` | WhatsApp Web Multi-Device client, protobufs, `sqlstore`, `appstate` | No |
| `modernc.org/sqlite` | Pure-Go SQLite driver (`database/sql` driver `"sqlite"`) for `sqlstore` | No |
| `google.golang.org/protobuf` | Protobuf scalar helpers (`proto.String`, `proto.Bool`, `proto.Uint32`, etc.) | No |
| `github.com/mdp/qrterminal/v3` | Terminal half-block QR code rendering for QR auth mode | No |

External host binary (already required by the existing project):
- `ffmpeg` (verified installed: FFmpeg 9.1 full_build with `libwebp`, `libwebp_anim`, `libopus`) for image-to-WebP, animated video-to-WebP, and first-frame static video-to-WebP conversion.

---

## 3. Installation and Setup Instructions

```bash
go mod init whatsapp-sticker-bot
go get go.mau.fi/whatsmeow@latest
go get modernc.org/sqlite@latest
go get google.golang.org/protobuf@latest
go get github.com/mdp/qrterminal/v3@latest
go mod tidy
```

Environment prerequisites:
- Go >= 1.26 (local environment: `go1.27.4 windows/amd64`, `CGO_ENABLED=0`).
- `ffmpeg` on `PATH` (or `FFMPEG_PATH` environment variable).
- No C compiler (`gcc`) required when using `modernc.org/sqlite`.

---

## 4. Client Initialization

Verified APIs (`store/sqlstore/container.go`, `client.go`, `store/clientpayload.go`):

1. Optionally set companion device display props before connecting (mirrors Baileys `Browsers.ubuntu('Chrome')`):
   ```go
   store.DeviceProps.Os = proto.String("Ubuntu")
   store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_CHROME.Enum()
   ```
2. Open SQLite container with foreign keys enabled (CRITICAL for `modernc.org/sqlite`: `sqlstore.Container.Upgrade` runs `PRAGMA foreign_keys` and returns an error if not enabled!):
   ```go
   dsn := fmt.Sprintf("file:%s?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)", dbPath)
   container, err := sqlstore.New(ctx, "sqlite", dsn, waLog.Noop)
   deviceStore, err := container.GetFirstDevice(ctx)
   ```
3. Construct client:
   ```go
   client := whatsmeow.NewClient(deviceStore, waLog.Noop)
   client.EnableAutoReconnect = true
   client.InitialAutoReconnect = true
   client.AutoTrustIdentity = true
   ```
4. Register event handler (`client.AddEventHandler(handler)`) before calling `client.Connect()`.

---

## 5. Authentication and QR / Pairing Code Linking

Verified APIs (`client.go`, `pair.go`, `Client.GetQRChannel`, `Client.PairPhone`):

- **Existing session check:** If `client.Store.ID != nil`, skip pairing and call `client.Connect()`.
- **QR Code mode (`AUTH_METHOD=qr` or interactive `[1]` default):**
  1. Call `qrChan, err := client.GetQRChannel(ctx)` **before** `client.Connect()`.
  2. Call `err = client.Connect()`.
  3. Consume `qrChan`:
     - `evt.Event == "code"` -> render `qrterminal.GenerateHalfBlock(evt.Code, qrterminal.L, os.Stdout)`.
     - `evt.Event == "success"` -> linked.
     - `evt.Event == "timeout"` / `"error"` -> log and handle retry/exit.
- **Pairing Code mode (`AUTH_METHOD=pairing` or interactive `[2]`):**
  1. Normalize phone number (digits only; leading `0` -> `62`).
  2. Call `qrChan, err := client.GetQRChannel(ctx)` before `client.Connect()`.
  3. Call `err = client.Connect()`.
  4. Wait for the first `evt.Event == "code"` on `qrChan` (verified from `PairPhone` GoDoc: *"You should also wait for `*events.QR` before calling this to ensure the connection is fully established. If using Client.GetQRChannel, wait for the first item in the channel."*).
  5. Call:
     ```go
     code, err := client.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
     ```
     Note from GoDoc: `clientDisplayName` **must** match `Browser (OS)` (e.g., `"Chrome (Linux)"`), otherwise WhatsApp returns HTTP 400. Format code as `XXXX-XXXX` if unformatted.
- **`--clean` / `--reset` CLI flags:** Remove the SQLite session file (and `-wal`/`-shm` sidecars) before opening `sqlstore.New`.

---

## 6. Session Persistence

- Stored in a single SQLite database file: `./data/whatsmeow.db` (configurable via `SESSION_DB_PATH`, default inside `data/` or `./auth_info/whatsmeow.db` — using `./auth_info/whatsmeow.db` keeps session credentials inside the already-gitignored `auth_info/` directory and preserves `AGENTS.md` session directory convention!).
- `sqlstore` persists device credentials, Noise/Identity keys, Signal sessions, PreKeys, SenderKeys, App State Sync keys, App State versions/MACs, and LID/PN mappings automatically across restarts.
- **Migration Note:** Baileys multi-file JSON auth (`auth_info/creds.json`, etc.) cannot be imported into `whatsmeow`'s SQLite schema. A one-time re-link (QR or Pairing Code) is required for the Go bot. Any existing Baileys files in `auth_info/` are not deleted unless `--clean`/`--reset` is explicitly passed.

---

## 7. Event Handling

Verified event types in `go.mau.fi/whatsmeow/types/events`:

| Event Type | Handling in Migrated Bot |
|---|---|
| `*events.Connected` | Reset reconnect state, log `Bot connected successfully.`, initialize/sync chat hygiene, trigger `FetchAppState` for `WAPatchRegularLow`/`WAPatchRegularHigh` if needed, start 30-minute cleanup ticker. |
| `*events.Disconnected` | Log disconnect; `whatsmeow` handles built-in auto-reconnect (`EnableAutoReconnect = true`). |
| `*events.LoggedOut` | Log `Logged out. Perlu pairing ulang.`, stop cleanup scheduler, do not reconnect. |
| `*events.StreamReplaced` | Log stream replacement warning, stop cleanup scheduler. |
| `*events.AppStateSyncComplete` | Trigger `FlushPendingHygiene` once `regular_low` / `regular_high` sync finishes. |
| `*events.HistorySync` | Ignore `FULL` payloads (matches Baileys `syncFullHistory: false`), allow bootstrap/recent metadata so app-state keys arrive naturally. |
| `*events.Message` | Enqueue into per-JID FIFO scheduler (ignoring `Info.IsFromMe`, `Info.IsGroup`, `status@broadcast`, `IsBroadcastList()`). |

---

## 8. Message Receiving and Sending

Verified APIs (`types/events/events.go`, `send.go`, `receipt.go`, `presence.go`):

- **Unwrapping:** `events.Message` automatically unwraps incoming messages via `UnwrapRaw()` into `evt.Message`. For quoted messages (`ContextInfo.GetQuotedMessage()`), call `events.UnwrapMessage(quoted)` (verified in `types/events/events.go:380`) to strip ephemeral, view-once (v1/v2/v2ext), and document-with-caption wrappers.
- **Extracting text:**
  - `msg.GetConversation()`
  - `msg.GetExtendedTextMessage().GetText()`
  - `msg.GetImageMessage().GetCaption()`
  - `msg.GetVideoMessage().GetCaption()`
- **Extracting ContextInfo / Quoted Message:**
  - Check `msg.GetExtendedTextMessage().GetContextInfo()`, `msg.GetImageMessage().GetContextInfo()`, `msg.GetVideoMessage().GetContextInfo()`.
- **Sending text reply (quoted):**
  ```go
  &waE2E.Message{
      ExtendedTextMessage: &waE2E.ExtendedTextMessage{
          Text: proto.String(text),
          ContextInfo: &waE2E.ContextInfo{
              StanzaID:      proto.String(orig.Info.ID),
              Participant:   proto.String(orig.Info.Sender.ToNonAD().String()),
              QuotedMessage: orig.Message,
          },
      },
  }
  ```
  (Or plain `&waE2E.Message{Conversation: proto.String(text)}` when unquoted.)
- **Send response:** `resp, err := client.SendMessage(ctx, chatJID, msg)` returns `whatsmeow.SendResponse{ID, Timestamp, Chat, Sender}` used to record outgoing message references for `seen_jids.json`.
- **Read receipts:** `client.MarkRead(ctx, []types.MessageID{evt.Info.ID}, time.Now(), evt.Info.Chat, evt.Info.Sender)` (best-effort async).
- **Typing presence:** `client.SendChatPresence(ctx, chatJID, types.ChatPresenceComposing, types.ChatPresenceMediaText)` and `types.ChatPresencePaused` in `defer`.
- **Reactions:** `client.SendMessage(ctx, chatJID, client.BuildReaction(chatJID, senderJID, msgID, "\u23F3"))` and `whatsmeow.RemoveReactionText` (`""`) in `defer`.

---

## 9. Command Processing Integration

Preserve exact routing and scheduling architecture using idiomatic Go concurrency:
- **Per-JID FIFO Queue + Bounded Workers (`internal/scheduler`):**
  - Map of `jid -> []incomingJob`, pending queue, and active worker cap (`MaxConcurrentChats`, default `4`).
  - Goroutine per active JID drains its slice sequentially until empty, preventing cross-chat head-of-line blocking while guaranteeing strict FIFO per JID.
- **Sliding-Window Rate Limiter (`internal/ratelimit`):**
  - Mutex-protected slice of `time.Time` timestamps within the last 60 seconds; max `MaxChatsPerMinute` (default `20`). Excess messages logged and silently dropped.
- **Command Router (`internal/bot`):**
  - Exact matching for `/vsticker*`, `/sticker`, `/stiker`, `/help`, `/status`, uncaptioned image hint, and fallback message.
  - Recovers from any panic inside message handlers so the bot process never crashes.

---

## 10. Media Download and Upload

Verified APIs (`download.go`, `upload.go`):

- **Image Download:**
  ```go
  data, err := client.Download(ctx, imgMsg)
  ```
  Works identically for direct `evt.Message.GetImageMessage()` and quoted `quoted.GetImageMessage()` because `waE2E.ImageMessage` implements `whatsmeow.DownloadableMessage`.
- **Video Download (with 16 MB cap):**
  - Pre-check `videoMsg.GetFileLength() > uint64(cfg.MaxVideoBytes)` -> return `UserError("Video terlalu besar (maks 16MB).")`.
  - Use `client.DownloadToFile(ctx, videoMsg, outFile)` (or `client.Download` + length check) and verify resulting byte count `<= cfg.MaxVideoBytes`.
- **Sticker Upload:**
  - Verified in `download.go:103` (`"StickerMessage": MediaImage`): stickers MUST be uploaded using `whatsmeow.MediaImage`:
    ```go
    up, err := client.Upload(ctx, webpBytes, whatsmeow.MediaImage)
    ```
  - Construct `&waE2E.StickerMessage`:
    ```go
    stickerMsg := &waE2E.StickerMessage{
        URL:           proto.String(up.URL),
        DirectPath:    proto.String(up.DirectPath),
        MediaKey:      up.MediaKey,
        FileEncSHA256: up.FileEncSHA256,
        FileSHA256:    up.FileSHA256,
        FileLength:    proto.Uint64(up.FileLength),
        Mimetype:      proto.String("image/webp"),
        Width:         proto.Uint32(512),
        Height:        proto.Uint32(512),
        IsAnimated:    proto.Bool(isAnimated),
        StickerSentTS: proto.Int64(time.Now().UnixMilli()),
        ContextInfo:   quoteCtx, // nil for static image sticker, populated for video stickers
    }
    ```

---

## 11. Sticker Generation

### Static Image -> 512x512 WebP (`internal/media`)
- Uses `ffmpeg` (no CGO / no `sharp` required; FFmpeg automatically handles JPEG/PNG/WebP/GIF/HEIF and EXIF auto-orientation):
  - Default (`fill`, preserving exact `index.js:212` behavior):
    `-y -i <in> -vf scale=512:512 -c:v libwebp -lossless 0 -q:v 80 -frames:v 1 <out>`
  - Optional `STICKER_FIT=contain` (transparent padding per `PRD.md` FR-006):
    `-y -i <in> -vf scale=512:512:force_original_aspect_ratio=decrease,format=rgba,pad=512:512:(ow-iw)/2:(oh-ih)/2:color=0x00000000 -c:v libwebp -lossless 0 -q:v 80 -frames:v 1 <out>`
  - Timeout: 30s. Temp input/output files cleaned in `defer`.

### Pure-Go WebP EXIF Injection (`internal/media/exif.go`)
- Replaces `node-webpmux` with a zero-dependency pure-Go RIFF/WebP chunk writer:
  - Constructs the exact 22-byte TIFF/EXIF header (`49 49 2A 00 08 00 00 00 01 00 41 57 07 00 <len:4 LE> 16 00 00 00`) followed by UTF-8 JSON `{"sticker-pack-name":...,"sticker-pack-publisher":...}`.
  - Parses RIFF chunks of the input WebP:
    - If `VP8X` exists (animated or extended WebP): sets EXIF flag bit (`0x08`) in byte 0 of `VP8X` payload, removes any prior `EXIF` chunk, appends new `EXIF` chunk with RIFF 2-byte alignment padding.
    - If simple `VP8 ` or `VP8L`: decodes canvas width/height from bitstream header, synthesizes a 10-byte `VP8X` chunk with EXIF bit (`0x08`) (and alpha bit `0x10` if `VP8L` has alpha), preserves original bitstream chunk, appends `EXIF` chunk.
  - Updates the 4-byte RIFF container payload length.
  - On parse error, falls back safely to returning the raw WebP bytes (matching `lib/config.js:110-112`).

---

## 12. Audio and Video Processing

- **Animated Video/GIF Sticker (`/vsticker [detik]`):**
  - Duration parsing: exact equivalent of `parseVStickerCommand` (`1..10`, decimal allowed, `<1` rejected, `>10` clamped to `10` with warning).
  - Pass 1 FFmpeg (`90s` context timeout):
    `-y -i <in> -t <dur> -vf scale=512:512:force_original_aspect_ratio=increase,crop=512:512,fps=15 -c:v libwebp -lossless 0 -compression_level 3 -q:v 60 -loop 0 -an -vsync 0 <out>`
  - Encoder fallback (if `libwebp` error in stderr): retry without `-c:v libwebp` flags.
  - Pass 2 FFmpeg if `size > 1 MB`: `fps=10`, `q:v=45`. Reject with user error if still `> 1 MB`.
- **Static First-Frame Video Sticker (`/sticker` on video):**
  - FFmpeg (`30s` context timeout):
    `-y -i <in> -vframes 1 -vf scale=512:512:force_original_aspect_ratio=increase,crop=512:512 <out>`
- **Temp cleanup & Locking:** Per-JID mutex/set lock (`Tunggu, stiker sebelumnya sedang diproses.`), `\u23F3` reaction set before work and cleared in `defer`, temp files removed in `defer`.

---

## 13. Sound Sticker Protocol & Implementation

### 13.1 Verified Protocol Findings

Verified across three independent sources:
- Installed `go.mau.fi/whatsmeow` (`v0.0.0-20261202155347-f9f3b1a41006`, `proto/waE2E/WAWebProtobufsE2E.pb.go`, `send.go`, `types/events/events.go`)
- `https://github.com/7ucg/whatsapp-docs/blob/main/WA_STICKERS.md` (Android `2.26.41.6` RE)
- `https://github.com/alkhrzmy/wa-sound-sticker` (tested native wire implementation)

WhatsApp Sound Stickers are **two separate encrypted media attachments** linked inside **one** protobuf message:

1. **Visual Attachment (`image/webp`, `<= 500 KB` default for Android save compatibility):**
   - Uploaded via `client.Upload(ctx, webpBytes, whatsmeow.MediaImage)` (`WhatsApp Image Keys`).
   - Must be an **Animated WebP** (`VP8X` animation bit `0x02` + EXIF bit `0x08`, `ANIM` + `ANMF` chunks, `IsAnimated = true`).
   - Static photos paired with audio are wrapped as a valid **2-frame Animated WebP** (splitting audio duration across two `ANMF` frames when both fit inside the 500 KB budget, falling back to 1 frame otherwise).
   - Carries a **26-byte big-endian TIFF EXIF chunk** (`MM\0*`, IFD0 offset `8`, 1 entry, tag `0x5741` `"WA"`, type `7` UNDEFINED, count, offset `26`, next IFD `0`) containing UTF-8 JSON:
     ```json
     {
       "sticker-pack-id": "<deterministic-uuid>",
       "sticker-pack-name": "<packName>",
       "sticker-pack-publisher": "<packPublisher>",
       "emojis": ["🔊"],
       "sound-sha256": "<base64 SHA-256 of UNENCRYPTED OGG/Opus bytes>"
     }
     ```
2. **Audio Attachment (`audio/ogg; codecs=opus`, `<= 950 KB`):**
   - Uploaded separately via `client.Upload(ctx, oggBytes, whatsmeow.MediaAudio)` (`WhatsApp Audio Keys`).
   - Normalized via a clean **48 kHz mono `pcm_s16le` WAV** intermediate (`-vn -map 0:a:0 -af aresample=48000:first_pts=0,afade=t=in:st=0:d=0.008[,afade=t=out:...]`) before encoding with `libopus` (`-vbr on`, `-map_metadata -1`, bitrate/application stepdown `32k/audio -> 24k/audio -> 16k/voip -> 12k/voip`), eliminating MP4 edit-list / non-zero `start_pts` quirks rejected by Android's sandboxed `opusfile.wasm`.
   - Computes a 64-byte normalized `Waveform` (`0..100`) directly from the PCM WAV.
   - **`Mimetype` MUST be `"audio/ogg; codecs=opus"`** (plain `"audio/ogg"` renders silently); **`PTT` (field 6) is omitted (`nil`)**.
3. **Verified Single-Message Protobuf Envelope (Native in `whatsmeow` `f9f3b1a` — no custom proto patching required):**
   ```text
   waE2E.Message {
     AudioStickerMessage (field 134): *waE2E.FutureProofMessage {
       Message (field 1): *waE2E.Message {
         StickerMessage (field 26): *waE2E.StickerMessage {
           URL (1), FileSHA256 (2), FileEncSHA256 (3), MediaKey (4),
           Mimetype (5) = "image/webp", Height (6), Width (7), DirectPath (8),
           FileLength (9), MediaKeyTimestamp (10, seconds), IsAnimated (13) = true,
           ContextInfo (17), StickerSentTS (18, milliseconds),
           IsAvatar (19) = false, IsAiSticker (20) = false, IsLottie (21) = false,
           Premium (24) = 0,
           Emojis (25) = "🔊",
           Audio (field 26, *waE2E.StickerMessage_AudioMessage): {
             AudioMessage: *waE2E.AudioMessage {
               URL (1), Mimetype (2) = "audio/ogg; codecs=opus",
               FileSHA256 (3, plaintext OGG SHA-256), FileLength (4),
               Seconds (5), MediaKey (7), // field 6 (PTT) omitted
               FileEncSHA256 (8, ciphertext+MAC SHA-256), DirectPath (9),
               MediaKeyTimestamp (10, seconds), Waveform (19, 64 bytes)
             }
           }
         }
       }
     }
   }
   ```
   - `whatsmeow`'s `send.go:932-958` calls `events.UnwrapMessage(msg)`, which unwraps `AudioStickerMessage` (`types/events/events.go:425-427`) and automatically sets stanza attributes `type="media"` and `mediatype="sticker"`.

### 13.2 Processing, Upload & Builder Architecture

- **Media Pipeline (`internal/media/soundsticker.go`, `internal/media/exif.go`):**
  - Bounded FFmpeg concurrency semaphore (`MAX_CONCURRENT_FFMPEG`, default `2`) shared across all conversions.
  - **Scenario A (Video with Audio):** `ProbeMedia` (`ffprobe`) confirms audio track -> single-decode dual-output FFmpeg pass writes `visual.webp` (`512x512`, `15 fps`, `q=55`) and normalized 48 kHz mono `pcm_s16le` WAV (`aresample=48000:first_pts=0` + fades) -> pure-Go 64-bar waveform + clean OGG/Opus encode (`<= 950 KB`) -> WebP size-cap stepdowns (`<= 500 KB`, preserving `512x512` across FPS/quality tiers first) -> `BuildSoundStickerMetadata` (`sound-sha256`) -> `InjectSoundStickerExifWithBudget` -> `ValidateSoundStickerAssets`.
  - **Scenario B (Photo + Audio):** Parallel FFmpeg encoding (512x512 `contain` transparent-pad WebP + PCM-normalized 48 kHz mono OGG/Opus + 64-bar waveform) -> wrapped as 2-frame animated WebP (when within 500 KB budget) with EXIF `sound-sha256` -> `ValidateSoundStickerAssets`.
  - **Scenario C (Video without Audio):** `ProcessVideoToSoundSticker` returns `ErrNoAudioTrack`; handler falls back to standard animated sticker (`ConvertToVideoSticker`), never emitting an invalid Sound Sticker with empty audio.
- **Upload & Construction (`internal/bot/client.go`, `internal/bot/soundsticker.go`):**
  - `waClientAdapter.SendSoundSticker` validates assets, uploads WebP (`MediaImage`) and OGG/Opus (`MediaAudio`) **in parallel**, builds a single `*waE2E.Message` via `SoundStickerBuilder.Build` (verifying `base64(AudioUpload.FileSHA256) == EXIF sound-sha256`), and sends once via `client.SendMessage`.
- **User Input & Pending Association (`internal/bot/handler.go`, `internal/bot/soundsticker.go`):**
  - Command: `/ssticker [detik]` (aliases `/soundsticker`, `/asticker`), plus `/cancel`.
  - Supports: video caption/reply (Scenarios A & C), 1-step photo caption `/ssticker` replying to an audio message, and 2-step photo <-> audio pairing via `PendingMediaStore` keyed by `(ChatJID, SenderJID)` with 2-minute TTL, max-entry cap, and automatic temp file cleanup.

### 13.3 Known Limitations & Real-Device Verification Status

- **Recipient client feature rollout:** WhatsApp's `sound_stickers_consumption_enabled` flag is rolling out progressively across Android/iOS/Web clients. Clients without the flag enabled may render a silent animated sticker or an unsupported placeholder.
- **Real WhatsApp Testing Status:** Unit tests, real FFmpeg/ffprobe media validation, EXIF/hash verification, and protobuf wire round-trip tests all pass locally. **Real WhatsApp device-to-device send/playback testing is pending** because the sandbox outbound proxy blocks `web.whatsapp.com` (HTTP 403) and requires live testing on the user's linked WhatsApp account and recipient device.

---

## 14. Database Integration

1. **WhatsApp Session Database (`sqlstore` + `modernc.org/sqlite`):**
   - Path: `./auth_info/whatsmeow.db` (configurable via `SESSION_DB_PATH`).
   - Pragmas: `foreign_keys(1)`, `busy_timeout(5000)`, `journal_mode(WAL)`.
   - Automatically upgraded by `sqlstore.New`.
2. **Chat Hygiene State (`./data/seen_jids.json`):**
   - Preserves the exact JSON schema and file path used by the Node.js bot so existing `@lid` entries in `data/seen_jids.json` load seamlessly with zero data loss.
   - Supports legacy numeric entries as well as full `{ firstSeen, lastActivity, lastClearedAt, archived, lastMessage }` objects.
   - Debounced (1s) atomic persistence (`seen_jids.json.tmp` -> `os.Rename`), flushed on graceful shutdown.

---

## 15. Logging and Error Handling

- **WhatsApp internal logger:** `waLog.Noop` by default (mirrors Baileys `pino({ level: 'silent' })`), optionally enabled via `WA_LOG_LEVEL` env var (`INFO`/`DEBUG`/`WARN`).
- **Application logger:** Standard `log` / `fmt` output with clean bracketed prefixes (`[Auth]`, `[Queue]`, `[RateLimit]`, `[vsticker]`, `[Hygiene]`, `[Privacy]`) and **no emoji**.
- **Error isolation:**
  - Dedicated `UserError` struct (`errors.As`) separates user-facing Indonesian error replies from internal diagnostics.
  - `defer recover()` inside queue workers prevents panics from terminating the process.
  - Non-fatal helpers (`SendChatPresence`, `MarkRead`, `BuildReaction`) swallow errors silently.

---

## 16. Reconnection Strategy

- `client.EnableAutoReconnect = true` and `client.InitialAutoReconnect = true` provide native exponential/backed-off reconnection on transient WebSocket and network failures.
- `*events.LoggedOut` and `*events.StreamReplaced` are treated as terminal disconnects (no reconnect loop; logs `Logged out. Perlu pairing ulang.` and stops hygiene ticker).
- On `*events.Connected`, resets state, syncs App State if needed, flushes pending hygiene, and restarts the 30-minute cleanup ticker.
- `SIGINT`/`SIGTERM` triggers clean shutdown: cancels root context, stops cleanup ticker, calls `client.Disconnect()`, flushes `seen_jids.json`, and closes SQLite container.

---

## 17. Existing Feature-to-whatsmeow Compatibility Mapping

| Existing Feature (Baileys) | Compatibility | whatsmeow Implementation |
|---|---|---|
| QR Code Auth | Directly supported | `client.GetQRChannel` + `qrterminal.GenerateHalfBlock` |
| Pairing Code Auth | Directly supported | `client.GetQRChannel` (wait 1st event) + `client.PairPhone(..., PairClientChrome, "Chrome (Linux)")` |
| Persistent Session & `--clean`/`--reset` | Adapted (SQLite) | `sqlstore.New("sqlite", ...)` in `./auth_info/whatsmeow.db` |
| Auto-Reconnect (except `loggedOut`) | Directly supported | `EnableAutoReconnect = true`, handle `*events.LoggedOut` |
| Resilient Signal Session Reset | Built into whatsmeow | Native Signal retry + `AutoTrustIdentity = true` |
| DM-Only Filtering | Directly supported | `!Info.IsFromMe && !Info.IsGroup && Chat != status@broadcast && !Chat.IsBroadcastList()` |
| Message Unwrapping | Directly supported | `events.Message` auto-unwrap + `events.UnwrapMessage(quoted)` |
| Per-JID FIFO Queue & Max 4 Concurrent | Custom Go (idiomatic) | `internal/scheduler` goroutine worker pool + per-JID slice queues |
| Sliding-Window Rate Limit (20/min) | Custom Go (idiomatic) | `internal/ratelimit` mutex-guarded sliding window |
| Read Receipts & Typing Presence | Directly supported | `client.MarkRead`, `client.SendChatPresence` |
| Static Image Sticker (`/sticker`, `/stiker`) | Adapted (`sharp` -> `ffmpeg`) | `client.Download` -> `ffmpeg` -> pure-Go EXIF -> `client.Upload(MediaImage)` -> `StickerMessage` |
| Static Video Sticker (`/sticker`) | Directly supported | `client.DownloadToFile` -> `ffmpeg -vframes 1` -> pure-Go EXIF -> `SendMessage` (quoted) |
| Animated Video Sticker (`/vsticker [sec]`) | Directly supported | `client.DownloadToFile` (16 MB cap) -> 2-pass `ffmpeg` (`<=1 MB`) -> pure-Go EXIF -> `StickerMessage{IsAnimated: true}` |
| Sticker EXIF Pack Metadata | Custom Go (pure Go) | `internal/media/exif.go` RIFF/VP8X EXIF chunk injector |
| Hourglass Reaction UX | Directly supported | `client.BuildReaction` (`\u23F3` -> `""`) |
| Auto-Archive First Contact | Directly supported | `client.SendAppState(ctx, appstate.BuildArchive(jid, true, ts, msgKey))` |
| Proactive App State Key Sync | Adapted (native whatsmeow) | `client.FetchAppState` (automatically invokes `requestMissingAppStateKeys` on `ErrKeyNotFound`) + check `Store.AppStateKeys.GetLatestAppStateSyncKeyID` |
| 24h Bot-Side Chat Clear | Custom PatchInfo (verified) | `appstate.PatchInfo{Type: WAPatchRegularHigh, Mutations: [{Index: [IndexClearChat, jid, "1", "0"], Version: 6, Value: {ClearChatAction: ...}}]}` via `client.SendAppState` |
| Sound Stickers (`/ssticker [sec]`) | Implemented (native proto) | Dual upload (`MediaImage` + `MediaAudio`) + `SoundStickerBuilder` (`AudioStickerMessage` field 134 -> `StickerMessage.AudioMessage` field 26) + BE `0x5741` EXIF (`sound-sha256`); pending live device test |

---

## 18. Proposed Go Project Architecture

```text
whatsapp_bot/
├── go.mod
├── go.sum
├── cmd/
│   └── bot/
│       └── main.go              # Entry point, CLI flags (--clean/--reset), wiring, signal shutdown
├── internal/
│   ├── config/
│   │   └── config.go            # Env vars, defaults, directory helpers
│   ├── ratelimit/
│   │   ├── ratelimit.go         # Sliding-window rate limiter
│   │   └── ratelimit_test.go
│   ├── scheduler/
│   │   ├── scheduler.go         # Per-JID FIFO queue with bounded concurrency
│   │   └── scheduler_test.go
│   ├── media/
│   │   ├── exif.go              # Pure-Go WebP RIFF/VP8X EXIF metadata injector
│   │   ├── exif_test.go
│   │   ├── sticker.go           # Image/video FFmpeg conversion, /vsticker parser, 2-pass compression
│   │   └── sticker_test.go
│   ├── hygiene/
│   │   ├── store.go             # seen_jids.json load/normalize/debounced atomic save
│   │   ├── hygiene.go           # Auto-archive, ClearChat patch builder, app-state readiness, 24h ticker
│   │   └── hygiene_test.go
│   └── bot/
│       ├── auth.go              # Interactive QR & Pairing Code linking, phone normalization
│       ├── client.go            # whatsmeow sqlstore/client lifecycle & event dispatch
│       ├── handler.go           # Message filtering, command routing, sticker & video orchestration
│       └── handler_test.go
├── auth_info/                   # Runtime SQLite session DB (gitignored)
├── data/
│   └── seen_jids.json           # Persisted chat hygiene state (preserved)
└── tmp/                         # Runtime temp conversion files (gitignored)
```

---

## 19. File Migration and Replacement Strategy

1. **During Phases 5–6 (Side-by-Side Coexistence):**
   - Create `go.mod`, `cmd/bot/`, and `internal/...` alongside existing Node.js files.
   - Keep `index.js`, `lib/`, `package.json`, `package-lock.json`, `node_modules/` untouched until Go implementation passes validation.
   - Never delete `data/seen_jids.json`, `PRD.md`, `AGENTS.md`, `IMPLEMENTATION.md`, `PROJECT_CONTEXT.md`, or `whatsmeowImplementation.md`.
2. **During Phase 7 (Cleanup — ONLY after validation passes):**
   - Remove `index.js`, `lib/`, `package.json`, `package-lock.json`, `node_modules/`, `test-archive.js`, `src/.gitkeep` (if unused).
   - Update `.gitignore` for Go build artifacts and runtime paths (`*.exe`, `/bot`, `auth_info/`, `tmp/`, `logs/`, `.env`).
   - Add/update `README.md` for Go build & run instructions.

---

## 20. Testing and Validation Requirements

1. **Static Validation:**
   - `gofmt -l .` (clean formatting)
   - `go vet ./...`
   - `go test -v ./...`
   - `go build -o whatsapp-bot.exe ./cmd/bot`
2. **Automated Unit & Integration Tests (FFmpeg + SQLite + RIFF/EXIF):**
   - `/vsticker` argument parsing (default, integers, decimals, `<1`, `>10` warning, malformed args).
   - Real FFmpeg static image sticker generation (`fill` and `contain`), first-frame video extraction, animated WebP 2-pass compression, and size limits.
   - Pure-Go EXIF injection on real FFmpeg-generated `VP8 `, `VP8L`, and animated `VP8X` WebP files — verified byte-level RIFF validity and exact JSON payload round-trip.
   - `seen_jids.json` loading (including existing `@lid` entries & legacy numeric entries), atomic save, debounce flush, and `ClearChat` / `Archive` patch structure verification.
   - Per-JID FIFO ordering & concurrency bound (`maxConcurrentChats`), sliding-window rate limiter, message filtering & command routing.
   - `sqlstore` initialization with `modernc.org/sqlite` (`CGO_ENABLED=0`) verifying `PRAGMA foreign_keys` passes `Upgrade()` and persists across re-open.
3. **Live Functional Validation (Requires Real WhatsApp Device Link):**
   - QR / Pairing Code authentication, session persistence across restart, reconnect recovery, live message receive/reply, `/help`, `/status`, `/sticker` (image & video), `/vsticker`, `/ssticker`, auto-archive, and 24h clear.
   - Per `IMPLEMENTATION.md` Phase 6.4, any live WhatsApp tests not yet executed with a linked phone MUST be reported honestly as *"Implemented and unit-tested; live WhatsApp pairing/testing pending"* rather than falsely claimed as verified.

---

## 21. Server & Runtime Optimization (2 GB RAM Linux Target)

### 21.1 Architecture & Controls Implemented

1. **Bounded Media Worker Queue (`internal/media/worker.go`, `sticker.go`, `soundsticker.go`):**
   - Fixed worker pool defaulting to `MEDIA_WORKERS=1` and bounded queue `MEDIA_QUEUE_MAX_SIZE=16` (`ErrMediaQueueFull` on overflow).
   - File-backed media pipeline across all paths: static images download directly to disk (`DownloadImageToFile` -> `ConvertImageFileToSticker`), WAV waveform extraction streams via a fixed 32 KB buffer (`computeWaveformFromWAV`), FFmpeg stderr buffer capped at 256 KB, and FFmpeg threads capped via `-threads`/`-filter_threads` (`FFMPEG_THREADS=2`).
   - Pre-processing validation: incoming size capped at `MAX_MEDIA_SIZE_MB=20`; incoming duration pre-checked via protobuf `Seconds` before download and via `ffprobe` before transcoding (`MAX_MEDIA_DURATION_SECONDS=180`).
   - Photo+Audio Sound Stickers run FFmpeg stages sequentially when `MEDIA_WORKERS <= 1` so concurrent FFmpeg processes never exceed `MEDIA_WORKERS`.
   - Removed deprecated `-vsync 0` in `/vsticker` encoding for FFmpeg 8/9 compatibility (`libwebp_anim` with `libwebp` fallback).
2. **Centralized Outgoing Message Queue (`internal/outbox/outbox.go`, `internal/bot/client.go`):**
   - Every outgoing `SendMessage` (`SendText`, `SendSticker`, `SendSoundSticker`, `SendReaction`) passes through `outbox.Queue`.
   - Timestamp-slot pacing (`MESSAGE_SEND_DELAY_MS=1500`): **0 ms delay** when sending a single response after idle; consecutive messages spaced by `>= SendDelay`.
   - Per-chat FIFO ordering + cross-chat round-robin fairness (`MESSAGE_SEND_WORKERS=1` default, bounded by `MESSAGE_QUEUE_MAX_SIZE=100`).
   - Media uploads complete before queueing so queued items hold only small protobuf structs rather than raw media buffers.
   - Duplicate prevention: stable caller-generated `MessageID` (`client.GenerateMessageID()`) reused across retries (`whatsmeow.SendRequestExtra{ID: outID}`) plus a 512-entry delivered-ID deduplication ring buffer.
   - Retry classification: exponential backoff + jitter (`MESSAGE_MAX_RETRIES=3`) for transient transport/timeout/5xx/429 errors, honoring `RetryAfterError` and WhatsApp `IQError` `backoff` attributes via global cooldown; permanent errors (`ErrRecipientNotOnWhatsApp`, `ErrNotLoggedIn`, 4xx) fail immediately without retry.
3. **Bounded Incoming Queue & Startup/Shutdown Hygiene (`internal/scheduler`, `internal/config`, `internal/bot/client.go`):**
   - Bounded `scheduler.NewBounded` (`INCOMING_QUEUE_MAX_SIZE=128`) with slice-element zeroing to prevent pointer retention.
   - Startup removes orphaned files in `tmp/`; optional `GO_MEMORY_LIMIT_MB` configures `debug.SetMemoryLimit`; `.env` loader (`loadDotEnv`) supports config file + env override with zero extra dependencies.
   - Shutdown stops incoming intake, cancels active FFmpeg processes via `mediaProc.Close`, drains queued outgoing messages cleanly via `outbox.Shutdown`, flushes `seen_jids.json`, cleans `tmp/`, and closes SQLite.
4. **Structured Resource Monitoring (`internal/monitor`):**
   - Periodic `[Resource]` and per-conversion `[MediaDiag]` structured `key=value` logs (`RESOURCE_MONITOR_ENABLED=true`, `RESOURCE_LOG_INTERVAL_SECONDS=60`).
   - Uses `/proc/self/status` + `syscall.Getrusage` on Linux (including FFmpeg child `Maxrss` via `os.ProcessState.SysUsage`) and `K32GetProcessMemoryInfo` + `GetProcessTimes` on Windows.

### 21.2 Measured Benchmark Results vs. Linux Server Estimates

> **Test Environment (Measured Locally):** Windows 11 (`windows/amd64`), Go `1.27.4` (`CGO_ENABLED=0`), FFmpeg `9.1` full_build (`-threads 2 -filter_threads 2`), `MEDIA_WORKERS=1`, `MESSAGE_SEND_WORKERS=1`, `MESSAGE_QUEUE_MAX_SIZE=100`. Networked WhatsApp WebSocket calls were mocked in workload tests because the local sandbox proxy blocks `web.whatsapp.com` (HTTP 403).

**Measured Locally (Actual Test Runs):**

| Workload | Go Heap Alloc | Go Process RSS | FFmpeg Child Peak RSS | Wall Time | CPU Utilization |
|---|---|---|---|---|---|
| Full `App` idle (SQLite + queues + monitor) | 2.02 MB | 16.66 MB (Peak 16.69 MB) | — | — | 0.0% (7 goroutines) |
| Normal message workload (36 msgs / 6 chats, 1 retry) | 1.67 MB | 73.41 MB* | — | ~740 ms (20 ms test delay) | 2.2% Go CPU |
| Image-to-sticker (1920x1080 PNG -> 512x512 WebP) | 1.82 MB | 73.49 MB* | 31.19 MB | 73 ms | ~107% FFmpeg (2 thr) |
| Video-to-animated-sticker (5s 720p MP4 -> WebP) | 2.09–4.51 MB | 73.46 MB* | 47.76 MB | 1,112 ms | ~131% FFmpeg (2 thr) |
| Sound Sticker (5s 720p MP4 dual-pass + Opus) | 3.58–5.13 MB | 72.91 MB* | 52.83 MB (dual) / 23.67 MB (Opus) | 1,074 ms + 51 ms | ~131% FFmpeg (2 thr) |
| Sound Sticker heavy (10s 1080p MP4 dual-pass) | — | — | 65.92 MB | 2,305 ms | ~186% FFmpeg (2 thr) |
| 4 concurrent video jobs (`MEDIA_WORKERS=1`) | 1.72–3.46 MB | 65.22 MB* (Peak 73.81 MB) | 47.76 MB (serialized, `PeakActive=1`) | 2,850 ms total | 2.2–4.3% Go / 1 FFmpeg |
| Compiled Linux static binary (`-ldflags="-s -w"`) | — | — | — | — | `amd64`: 18.04 MB, `arm64`: 17.06 MB |

*\*Note on test-harness RSS (`~65–73 MB`): `TestOptimizationRealisticWorkloadsAndMetrics` runs inside `go test` alongside fixture creation (1920x1080 RGBA bitmap in-process), whereas the standalone initialized `App` measured `16.66 MB` RSS and Go heap during all media workloads stayed within `1.7–5.1 MB`.*

**Estimated vs. Pending Verification on Target 2 GB RAM Linux Server:**
- **Estimated Linux runtime footprint (`MEDIA_WORKERS=1`, `FFMPEG_THREADS=2`):** ~20–45 MB Go bot RSS (with live WhatsApp Noise/Signal session) + ~50–120 MB peak FFmpeg child RSS for typical 720p–1080p clips (potentially ~150–250 MB for complex 4K/HEVC inputs), keeping total combined RAM well below 2 GB.
- **Pending confirmation on target Linux server:** Live 24-hour soak test with an active WhatsApp WebSocket connection, real user 1080p/4K mobile videos, and Linux `/proc` + `ffmpeg_peak_rss_mb` verification under real WhatsApp server latency and rate limits. Confirm 2 GB compliance only after running on the actual Linux host and observing `[Resource]` / `[MediaDiag]` logs.
