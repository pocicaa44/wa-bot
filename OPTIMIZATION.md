# OPTIMIZATION.md — Anti-Ban, Video Sticker Quality & Pure-Go Migration

Target: `whatsapp-sticker-bot` (Go `1.27.4`, `CGO_ENABLED=0`, `go.mau.fi/whatsmeow`, `modernc.org/sqlite`, `ffmpeg` + `ffprobe`), always-on di server Linux RAM 2 GB.

## 1. Anti-Ban & Anti-Suspend (`whatsmeow`)

### Risiko Saat Ini
1. **Pacing outbox metronomik** (`internal/outbox/outbox.go`): `waitTurn` menambahkan `SendDelay` tetap (`1500ms`) tanpa jitter. Pola interval konstan mudah terdeteksi sebagai bot.
2. **Respons interaksi instan** (`internal/bot/handler.go`): `MarkRead`, `composing`, dan reaksi `\u23F3` dikirim pada `0ms` setelah pesan masuk tanpa jeda natural manusia.
3. **Burst mutasi App State** (`internal/hygiene/hygiene.go`): `flushPendingArchivesLocked` memproses semua chat tertunda tanpa jeda antar-patch; `paceFn` default hanya `200-400ms` (terlalu agresif untuk batch besar).
4. **Loop reconnect pada error fatal** (`internal/bot/client.go`): pada `LoggedOut` atau `StreamReplaced`, `client.EnableAutoReconnect` tidak dimatikan sehingga client berisiko mencoba reconnect berulang ke sesi yang tidak valid/terblokir.
5. **Rate limiting** (`internal/ratelimit/ratelimit.go`): sudah silent-drop (tidak membalas pesan spam bertubi-tubi), namun perlu dukungan per-JID notice cooldown jika sewaktu-waktu peringatan dikirim.

### Solusi Terukur
| Area | File | Perubahan |
| :--- | :--- | :--- |
| Outbox jitter | `internal/outbox/outbox.go` | Tambah `SendJitter` (default `500ms`, env `MESSAGE_SEND_JITTER_MS`) menggunakan `crypto/rand` sehingga interval antar-kirim berada di rentang `[SendDelay, SendDelay+SendJitter]`. |
| Humanized UX timing | `internal/bot/handler.go` | Tambah jeda acak ringan sebelum `MarkRead` (250–700ms), sebelum reaksi `\u23F3` (150–350ms), dan minimum `composing` window (300–700ms) sebelum pengiriman stiker (tetap menghormati `ctx.Done()`). |
| Rate-limit notice cooldown | `internal/ratelimit/ratelimit.go` | Tambah `AllowNotice(key string, cooldown time.Duration) bool` (tetap bounded & thread-safe) agar peringatan spam maksimal 1× per JID per jendela waktu, sementara pesan berlebih tetap silent drop. |
| Hygiene throttling | `internal/hygiene/hygiene.go` | Tambah `m.paceFn(ctx)` antar-arsip di `flushPendingArchivesLocked` dan naikkan jitter pacing default ke `600-1400ms` agar patch `archive`/`deleteMessageForMe`/`clearChat`/`deleteChat` tidak meledak dalam satu burst. |
| Fatal disconnect stop | `internal/bot/client.go` | Set `a.client.EnableAutoReconnect = false` dan panggil `Disconnect()` pada `*events.LoggedOut` dan `*events.StreamReplaced`. Identitas device (`Ubuntu`/`CHROME`) dipertahankan konsisten. |

## 2. Kualitas Default Stiker Video (`.sv` & `.sa` — 512×512 WebP, ≤ 500 KB)

### Akar Masalah Artefak Cracking / Blocky
1. **Default quality terlalu rendah:** `.sv` default `q=50`, `.sa` mulai `q=55`.
2. **Scaler & pixel format kurang optimal:** `scale=512:512:...` tanpa `flags=lanczos+accurate_rnd+full_chroma_int`, dan seluruh mode memakai `format=rgba` meski `crop`/`fill` opaque (lebih efisien dengan `yuv420p`; `yuva420p` hanya untuk mode transparan `full`/`contain`).
3. **Compression level kurang efisien:** `-compression_level 3` menghasilkan file lebih besar dibanding `4`, memaksa encoder menurunkan `q` lebih cepat.
4. **Tangga fallback terlalu kasar:** `.sv` langsung melompat dari `(fps=15, q=50)` ke `(fps=10, q=35)`.

### Pipeline FFmpeg `libwebp` Baru
- **Scaler:** `scale=%d:%d:force_original_aspect_ratio=...:flags=lanczos+accurate_rnd+full_chroma_int`
  - Mode `crop`: `crop=512:512,fps=N,format=yuv420p` (opaque, hemat ukuran & lebih tajam).
  - Mode `full`/`contain`: `pad=512:512:(ow-iw)/2:(oh-ih)/2:color=0x00000000,fps=N,format=yuva420p` (preserves alpha).
- **Encoder tuning:** `-c:v libwebp_anim` (fallback `libwebp`), `-lossless 0`, `-compression_level 4`, `-preset default`, `-loop 0`, `-an`, `-map_metadata -1`.
- **Default `.sv`:** `q=72`, `fps=15`, `dur=5`, `fit=crop`.
- **Default `.sa` video:** mulai dari `q=70`, `fps=15` dengan filter `lanczos` + `yuv420p`.
- **Adaptive Size-Budget Ladder (≤ 500 KB):**
  - `.sv`: turunkan `q` bertahap terlebih dulu (`q -> 64 -> 56 -> 48 -> 40`) pada `fps` user, baru turunkan `fps` (`min(fps,12) q=45`, `min(fps,10) q=38`, `min(fps,8) q=30`). Selalu menghormati nilai `q` dan `fps` manual user sebagai batas atas (tidak pernah dinaikkan di atas pilihan user).
  - `.sa`: `512/15/60 -> 512/12/52 -> 512/12/42 -> 512/10/35 -> 512/8/28 -> 384/8/25 -> 256/8/20`, lalu fallback thumbnail statis.
- **Anggaran RAM 2 GB:** tetap memakai `-threads` / `-filter_threads` dari `FFMPEG_THREADS` (default `2`), `MEDIA_WORKERS=1`, timeout ketat (`90s`/`30s`), dan cleanup file `tmp/` via `defer SafeRemove`.

## 3. Migrasi Environment ke Pure Go (`whatsmeow`)

Hasil audit menunjukkan tidak ada lagi file `.js`, `.ts`, `package.json`, `package-lock.json`, atau `node_modules/` di repositori. Sisa referensi Node.js/Baileys hanya ada pada:
- `AGENTS.md` (masih berisi aturan lama Node.js/Baileys — harus ditulis ulang ke Go/`whatsmeow`).
- `whatsmeowImplementation.md` (dokumen referensi migrasi historis; tidak memengaruhi build/runtime).

Standarisasi:
- `CGO_ENABLED=0`, Go `1.27.4`, `modernc.org/sqlite`, `ffmpeg` + `ffprobe`.
- Dokumentasikan `GOMEMLIMIT` / `GO_MEMORY_LIMIT_MB`, `MESSAGE_SEND_JITTER_MS`, dan parameter baru di `.env.example`, `AGENTS.md`, dan `README.md`.
- Jalankan `go mod tidy` untuk memastikan `go.mod`/`go.sum` bersih.
