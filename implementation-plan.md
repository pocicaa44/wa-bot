# implementation-plan.md — Rencana Eksekusi

## Urutan Eksekusi

1. **Fase 2 — Pure-Go Environment & Cleanup**
   - Tulis ulang `AGENTS.md` agar 100% sesuai codebase Go `1.27.4` (`CGO_ENABLED=0`, `whatsmeow`, `modernc.org/sqlite`, `ffmpeg`/`ffprobe`, profil RAM 2 GB).
   - Update `.env.example` (tambah `MESSAGE_SEND_JITTER_MS=500`).
   - Update `README.md` (default `q=72` untuk `.sv`, `MESSAGE_SEND_JITTER_MS`).
   - Jalankan `go mod tidy`.

2. **Fase 3 — Anti-Ban & Anti-Suspend**
   - `internal/config/config.go`: tambah `DefaultMessageSendJitterMs = 500` dan field `MessageSendJitter time.Duration` (`MESSAGE_SEND_JITTER_MS`).
   - `internal/outbox/outbox.go`: tambah `SendJitter time.Duration` pada `Config` dan helper `jitterDuration` (`crypto/rand`) di `waitTurn`.
   - `internal/ratelimit/ratelimit.go`: tambah `AllowNotice(key string, cooldown time.Duration) bool` untuk membatasi balasan peringatan spam per JID.
   - `internal/hygiene/hygiene.go`: naikkan pacing jitter default ke `600-1400ms` dan panggil `m.paceFn(ctx)` antar-arsip di `flushPendingArchivesLocked`.
   - `internal/bot/handler.go`: tambah humanized delay ringan (via `sleepCtx`) sebelum `MarkRead`, reaksi `\u23F3`, dan pengiriman stiker (`composing` window).
   - `internal/bot/client.go`: teruskan `SendJitter` ke `outbox.New`, dan matikan `EnableAutoReconnect` + panggil `Disconnect()` pada `*events.LoggedOut` & `*events.StreamReplaced`.

3. **Fase 4 — Kualitas Default Stiker Video (`.sv` & `.sa`)**
   - `internal/media/args.go`: naikkan default `VideoStickerOptions.Quality` dari `50` ke `72`.
   - `internal/media/sticker.go`:
     - Filter `scale` memakai `flags=lanczos+accurate_rnd+full_chroma_int`.
     - Pixel format: `yuv420p` untuk `crop`/`fill`, `yuva420p` untuk `full`/`contain`.
     - Encoder: `-compression_level 4 -preset default`.
     - Adaptive size-budget ladder bertahap (turunkan `q` dulu, baru `fps`, selalu menghormati batas user).
   - `internal/media/soundsticker.go`:
     - Terapkan scaler `lanczos+accurate_rnd+full_chroma_int`, `yuv420p`, `-compression_level 4`, `-preset default`, default initial `-q:v 70`.
     - Haluskan preset fallback di `finalizeVideoWebPUnderLimit`.

4. **Fase 5 — Verifikasi**
   - Tambah/update unit test:
     - `internal/outbox/outbox_test.go`: test `SendJitter` menghasilkan delay acak dalam rentang `[SendDelay, SendDelay+SendJitter]`.
     - `internal/ratelimit/ratelimit_test.go`: test `AllowNotice` cooldown per key.
     - `internal/media/sticker_test.go` / `internal/media/args_test.go`: test default `q=72`, filter `lanczos`, `yuv420p`/`yuva420p`, dan `-compression_level 4`.
   - Jalankan:
     - `go vet ./...`
     - `go test ./...`
     - `CGO_ENABLED=0 go build ./cmd/bot`
   - Verifikasi tidak ada sisa referensi Node.js/Baileys di file config/dokumen aktif.

## Config / Env Var Baru

| Variable | Default | Keterangan |
| :--- | :--- | :--- |
| `MESSAGE_SEND_JITTER_MS` | `500` | Jitter acak tambahan (ms) di atas `MESSAGE_SEND_DELAY_MS` pada outbox |

## Definition of Done

- `AGENTS.md`, `.env.example`, dan `README.md` 100% berbasis Go + `ffmpeg`/`ffprobe`.
- Jitter outbox, humanized timing, hygiene batch pacing, dan fatal-disconnect stop aktif dan teruji.
- `.sv` & `.sa` menggunakan `lanczos`, `yuv420p`/`yuva420p`, `compression_level 4`, `preset default`, default quality lebih tinggi, dan adaptive size-budget ladder ≤ 500 KB.
- `go vet ./...`, `go test ./...`, dan `CGO_ENABLED=0 go build ./cmd/bot` lolos semua.
