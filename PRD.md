# Product Requirements Document (PRD)

## 1. Informasi Dokumen
- **Nama Produk:** WhatsApp Sticker Bot
- **Versi Dokumen:** 1.0
- **Status Dokumen:** Disetujui (Confirmed)
- **Terakhir Diperbarui:** 2026-12-07

---

## 2. Gambaran Umum Produk
- **Deskripsi Produk:** WhatsApp Sticker Bot adalah layanan otomatis berbasis pesan pribadi WhatsApp yang selalu aktif (*always-on*) untuk mengonversi media gambar maupun video/GIF menjadi stiker WhatsApp statis atau animasi lengkap dengan metadata pack stiker.
- **Visi Produk:** Menjadikan pembuatan stiker WhatsApp pribadi semudah mengirim pesan balasan di dalam satu percakapan tanpa perlu berpindah aplikasi.
- **Tujuan Produk:** Menyediakan mekanisme konversi media ke stiker yang cepat, gratis, andal, dan otomatis menjaga kebersihan kotak masuk akun bot.
- **Pernyataan Masalah (Problem Statement):** Membuat stiker WhatsApp—terutama stiker animasi dari potongan video maupun stiker statis dengan metadata pack khusus—umumnya memerlukan aplikasi pihak ketiga tambahan, langkah penyuntingan manual, dan pengelolaan berkas yang merepotkan pengguna.
- **Solusi yang Diusulkan:** Pengguna cukup mengirim atau membalas media (gambar atau video) dengan perintah teks sederhana di chat pribadi WhatsApp. Bot akan memvalidasi, mengonversi media sesuai standar stiker WhatsApp, menyematkan metadata pack, dan mengirimkannya kembali secara instan sebagai stiker siap pakai.
- **Latar Belakang dan Konteks:** Layanan ini dirancang untuk operasional berbiaya nol, berjalan terus-menerus untuk kebutuhan pribadi/terbuka melalui jalur pesan langsung (*direct message*), dengan pengelolaan antrean per pengirim dan pembersihan riwayat percakapan otomatis di sisi bot.

---

## 3. Tujuan dan Sasaran (Goals & Objectives)
- **Tujuan Produk:**
  1. Mengotomatiskan konversi gambar dan video/GIF menjadi stiker WhatsApp yang valid (ukuran dan dimensi sesuai standar platform).
  2. Menjaga ketersediaan layanan secara berkelanjutan dengan pemulihan koneksi otomatis.
  3. Menjaga kebersihan akun bot melalui pengarsipan otomatis dan pembersihan riwayat percakapan berkala tanpa menghapus riwayat di perangkat pengguna.
- **Tujuan Pengguna:**
  1. Membuat stiker statis atau animasi langsung dari ruang chat WhatsApp dalam hitungan detik.
  2. Mendapatkan umpan balik yang jelas ketika format, ukuran, atau perintah yang dikirim tidak valid.
- **Metrik Keberhasilan (Success Metrics):**
  - Rasio keberhasilan konversi media yang valid menjadi stiker siap pakai.
  - Stiker animasi dan statis yang dihasilkan memenuhi batas ukuran maksimum platform (≤ 1 MB) dan dimensi 512×512 piksel.
  - Bot tetap berjalan tanpa henti (*no crash*) meskipun menerima permintaan tidak valid atau terjadi kegagalan pada satu transaksi.
  - Percakapan yang tidak aktif ≥ 24 jam dibersihkan secara otomatis dari sisi akun bot.

---

## 4. Target Pengguna dan Peran (Target Users & Personas)
- **Target Audiens:** Pengguna WhatsApp yang ingin membuat stiker secara cepat melalui percakapan pribadi.
- **Peran Pengguna (User Roles):**

| Peran | Deskripsi | Hak Akses & Tanggung Jawab |
|---|---|---|
| **Pengguna Akhir (Sender)** | Siapa saja yang mengirim pesan pribadi (DM) ke nomor bot tanpa memerlukan daftar izin (*allowlist*) khusus. | Mengirim media dengan perintah stiker, membalas media dengan perintah stiker, serta menjalankan perintah `/help` dan `/status`. |
| **Administrator / Pemilik Bot** | Pemilik nomor WhatsApp yang menjalankan dan mengelola layanan bot. | Melakukan penautan awal akun (QR Code / Pairing Code), mengatur konfigurasi operasional (nama pack, penerbit, batas laju, masa retensi chat), memantau log operasional, dan mereset sesi bila diperlukan. |

---

## 5. Ruang Lingkup Produk (Product Scope)
- **Dalam Ruang Lingkup (In Scope):**
  - Penautan akun WhatsApp melalui QR Code atau Pairing Code dengan penyimpanan sesi persisten dan rekoneksi otomatis.
  - Pembuatan stiker statis dari gambar (`/sticker`, `/stiker`).
  - Pembuatan stiker statis dari frame pertama video (`/sticker`, `/stiker`).
  - Pembuatan stiker animasi dari video/GIF (`/vsticker [detik]`).
  - Penyematan metadata pack stiker (nama pack dan nama penerbit).
  - Perintah informasi layanan (`/help` dan `/status`).
  - Penjadwalan antrean FIFO per pengirim dengan batas pemrosesan paralel lintas percakapan.
  - Pembatasan laju permintaan (*sliding-window rate limit*).
  - Pengarsipan otomatis pada kontak pertama dan pembersihan riwayat chat otomatis setelah 24 jam tidak aktif di sisi akun bot.
- **Di Luar Ruang Lingkup (Out of Scope):**
  - Layanan di dalam grup WhatsApp dan pesan siaran (*broadcast* / status).
  - Sistem registrasi akun pengguna, manajemen multi-tenant, atau pembatasan berbasis *allowlist* pengguna.
  - Antarmuka web atau aplikasi seluler khusus untuk pengguna akhir.
  - Penyuntingan stiker lanjutan (penambahan teks manual di atas gambar, penghapusan latar belakang otomatis, atau pemotongan area kustom oleh pengguna).
- **Asumsi:**
  - Nomor WhatsApp yang digunakan bot memiliki koneksi internet yang stabil dan aktif.
  - Pengguna akhir memahami cara mengirim atau membalas pesan media di WhatsApp.
- **Batasan (Constraints):**
  - Seluruh interaksi pengguna akhir terbatas pada fitur pesan WhatsApp standar.
  - Ukuran output stiker dibatasi maksimal 1 MB agar dapat dikirim dan disimpan sebagai stiker WhatsApp yang valid.
  - Ukuran input video dibatasi maksimal 16 MB dan durasi animasi maksimal 10 detik.

---

## 6. User Stories dan Use Cases

### User Stories
- **US-01:** Sebagai pengguna, saya ingin mengirim gambar dengan caption `/sticker` agar gambar tersebut langsung diubah menjadi stiker statis.
- **US-02:** Sebagai pengguna, saya ingin membalas (*reply*) gambar atau video yang sudah ada di chat dengan `/sticker` agar saya tidak perlu mengirim ulang media tersebut.
- **US-03:** Sebagai pengguna, saya ingin mengirim video dengan caption `/vsticker 5` agar bot membuatkan stiker animasi berdurasi 5 detik.
- **US-04:** Sebagai pengguna, saya ingin melihat panduan perintah melalui `/help` dan mengecek apakah bot aktif melalui `/status`.
- **US-05:** Sebagai pemilik bot, saya ingin bot menautkan sesi secara persisten dan otomatis menyambung kembali saat koneksi terputus agar layanan tetap aktif tanpa pengawasan terus-menerus.
- **US-06:** Sebagai pemilik bot, saya ingin chat yang tidak aktif selama 24 jam dibersihkan otomatis di sisi bot agar kotak masuk bot tetap rapi tanpa menghapus riwayat di perangkat pengguna.

### Skenario Utama (Primary Use Cases)
1. **Konversi Gambar Menjadi Stiker Statis:** Pengguna mengirim gambar ber-caption `/sticker` → bot menampilkan status mengetik → bot mengonversi gambar ke 512×512 dengan rasio asli dan latar transparan → bot mengirim stiker dengan metadata pack.
2. **Konversi Video Menjadi Stiker Animasi:** Pengguna mengirim video ber-caption `/vsticker [detik]` → bot memvalidasi ukuran (≤ 16 MB) dan durasi (1–10 detik) → bot memotong bagian tengah video ke 512×512 dan mengonversinya ke stiker animasi (≤ 1 MB) → bot mengirim stiker.
3. **Konversi via Pesan Balasan (Quoted Media):** Pengguna membalas pesan gambar atau video dengan teks `/sticker`, `/stiker`, atau `/vsticker [detik]` → bot mengambil media dari pesan yang dibalas dan memprosesnya.

### Skenario Alternatif & Pengecualian (Alternative & Exceptional Scenarios)
- **Gambar tanpa caption perintah:** Bot membalas dengan pesan petunjuk singkat agar pengguna menambahkan caption `/sticker` atau membalas gambar tersebut dengan `/sticker`.
- **Durasi video melebihi 10 detik pada `/vsticker`:** Bot otomatis memangkas durasi menjadi 10 detik dan mengirimkan peringatan singkat kepada pengguna.
- **Video melebihi 16 MB:** Bot menolak pemrosesan dan mengirimkan pesan error satu baris kepada pengguna.
- **Pesan teks biasa (bukan perintah):** Bot memberikan respons pengarah singkat atau petunjuk penggunaan `/help`.
- **Kegagalan pemrosesan internal:** Bot mencatat kesalahan pada log sistem, mengirim pesan error satu baris ke pengguna, dan tetap berjalan normal untuk permintaan berikutnya.

---

## 7. Kebutuhan Fungsional (Functional Requirements)

### Modul 1: Autentikasi dan Manajemen Sesi
- **FR-001 — Penautan Akun Bot:**
  - **Deskripsi:** Sistem menyediakan mekanisme penautan akun WhatsApp pada saat pertama kali dijalankan atau setelah sesi direset.
  - **Alur Utama:** Administrator memilih metode penautan (QR Code atau Pairing Code), memindai QR atau memasukkan Pairing Code pada perangkat utama WhatsApp, lalu sistem menyimpan kredensial sesi secara persisten.
  - **Penanganan Kesalahan:** Jika terjadi kegagalan dekripsi sesi berulang dari lawan bicara, sistem melakukan pemulihan sesi komunikasi secara otomatis tanpa menghentikan layanan.
- **FR-002 — Rekoneksi Otomatis:**
  - **Deskripsi:** Sistem memantau status koneksi dan menyambung ulang secara otomatis apabila koneksi terputus.
  - **Aturan Bisnis:** Rekoneksi dilakukan dengan jeda bertahap (*backoff*) pada semua jenis pemutusan koneksi, kecuali jika sesi dicabut secara eksplisit (*logged out*).

### Modul 2: Pemrosesan Perintah dan Routing Pesan
- **FR-003 — Penyaringan Sumber Pesan:**
  - **Deskripsi:** Sistem hanya memproses pesan masuk dari percakapan pribadi langsung.
  - **Aturan Bisnis:** Pesan dari akun bot sendiri, percakapan grup, dan pesan siaran (*broadcast* / status) harus diabaikan.
- **FR-004 — Penjadwalan Antrean & Pembatasan Laju:**
  - **Deskripsi:** Sistem mengelola urutan pemrosesan pesan dan melindungi layanan dari lonjakan permintaan berlebih.
  - **Aturan Bisnis:**
    - Pesan dari satu pengirim yang sama diproses secara berurutan (FIFO).
    - Pemrosesan lintas pengirim berjalan paralel hingga batas maksimum percakapan bersamaan (default: 4 percakapan).
    - Jika pengirim melampaui batas laju (default: 20 pesan per menit dalam jendela geser), permintaan berlebih diabaikan secara diam-diam.
- **FR-005 — Perintah Bantuan (`/help`) dan Status (`/status`):**
  - **Deskripsi:** Pengguna dapat meminta daftar perintah yang tersedia (`/help`) dan informasi status operasional bot (`/status`).
  - **Output yang Diharapkan:** Pesan teks terformat rapi (tanpa emoji) berisi panduan penggunaan atau ringkasan status aktif bot.

### Modul 3: Pembuatan Stiker Statis
- **FR-006 — Konversi Gambar ke Stiker Statis:**
  - **Deskripsi:** Sistem mengonversi media gambar menjadi stiker statis melalui perintah `/sticker` atau `/stiker` (baik melalui caption langsung maupun membalas gambar).
  - **Persyaratan Input:** Media gambar yang dikirim langsung atau dikutip (*quoted*).
  - **Output yang Diharapkan:** Stiker statis berdimensi 512×512 piksel dengan kualitas terkompresi (~80) dan metadata pack stiker tersemat.
  - **Aturan Bisnis:** Gambar dengan rasio aspek non-persegi harus mempertahankan rasio aslinya dengan penambahan latar belakang transparan (*contain*) agar tidak terdistorsi.
- **FR-007 — Konversi Frame Pertama Video ke Stiker Statis:**
  - **Deskripsi:** Ketika pengguna menjalankan perintah `/sticker` atau `/stiker` pada media video (caption atau balasan), sistem mengekstrak frame pertama video untuk dijadikan stiker statis.
  - **Output yang Diharapkan:** Stiker statis 512×512 piksel dengan metadata pack stiker.

### Modul 4: Pembuatan Stiker Animasi
- **FR-008 — Konversi Video/GIF ke Stiker Animasi:**
  - **Deskripsi:** Sistem mengonversi media video atau GIF menjadi stiker animasi melalui perintah `/vsticker [detik]` (caption atau balasan).
  - **Persyaratan Input:** Video/GIF dengan ukuran maksimal 16 MB; parameter opsional `[detik]` berupa angka durasi.
  - **Aturan Validasi & Bisnis:**
    - Durasi default adalah 10 detik, minimal 1 detik.
    - Jika pengguna memasukkan durasi > 10 detik, sistem memangkasnya ke 10 detik dan menyertakan pesan peringatan.
    - Video non-persegi dipotong di bagian tengah (*center-crop*) menjadi 512×512 piksel.
    - Jika hasil awal melebihi 1 MB, sistem melakukan kompresi ulang otomatis dengan penyesuaian laju frame dan kualitas agar hasil akhir ≤ 1 MB.
    - Berkas sementara hasil pemrosesan harus dihapus setelah stiker selesai dikirim.

### Modul 5: Metadata Stiker
- **FR-009 — Penyematan Metadata Pack:**
  - **Deskripsi:** Setiap stiker statis maupun animasi yang dihasilkan wajib disisipi metadata identitas pack stiker.
  - **Aturan Bisnis:** Menggunakan nilai konfigurasi `Nama Pack` dan `Nama Penerbit` yang dapat disesuaikan oleh pemilik bot.

### Modul 6: Kebersihan Chat Otomatis (Bot-Side Hygiene)
- **FR-010 — Pengarsipan Otomatis Kontak Pertama:**
  - **Deskripsi:** Pada interaksi pertama dari suatu kontak, sistem menandai percakapan tersebut sebagai diarsipkan (*archived*) di sisi akun bot tanpa menghambat kecepatan balas perintah.
- **FR-011 — Pembersihan Riwayat Chat Berkala (24 Jam):**
  - **Deskripsi:** Sistem secara berkala (default setiap 30 menit) memeriksa daftar percakapan dan membersihkan riwayat chat di sisi akun bot untuk percakapan yang tidak memiliki aktivitas selama ≥ 24 jam.
  - **Aturan Bisnis:**
    - Pembersihan hanya berlaku pada akun bot; riwayat percakapan di sisi pengguna akhir tetap utuh.
    - Percakapan dengan aktivitas < 24 jam tidak boleh dibersihkan.
    - Sinkronisasi kunci status aplikasi harus dipastikan siap sebelum operasi arsip dan pembersihan dijalankan.

---

## 8. Aturan Bisnis (Business Rules)
1. **Eksklusivitas Chat Pribadi:** Bot hanya merespons pesan dari percakapan individu (1-on-1). Pesan grup dan siaran diabaikan sepenuhnya.
2. **Pencegahan Pengulangan Diri:** Pesan yang berasal dari akun bot sendiri selalu diabaikan untuk mencegah *infinite loop*.
3. **Kesesuaian Rasio Aspek:**
   - Gambar statis non-persegi menggunakan metode *contain* dengan latar transparan.
   - Video animasi non-persegi menggunakan metode *center-crop* 512×512.
4. **Batas Media & Laju:**
   - Ukuran input video maksimal: 16 MB.
   - Durasi stiker animasi: 1–10 detik.
   - Ukuran output stiker maksimal: 1 MB.
   - Batas laju default: 20 pesan/menit per pengguna.
5. **Kebijakan Retensi Chat:** Masa retensi chat di sisi bot adalah 24 jam sejak aktivitas terakhir.

---

## 9. Kebutuhan Non-Fungsional (Non-Functional Requirements)
- **NFR-001 — Keandalan (Reliability):** Kesalahan pada satu permintaan pengguna (misalnya media rusak, format tidak didukung, atau timeout pemrosesan) tidak boleh menghentikan proses utama bot. Sistem harus mencatat error ke log dan mengirim pesan kesalahan satu baris ke pengguna.
- **NFR-002 — Kinerja & Konkurensi (Performance):**
  - Pemrosesan satu percakapan tidak boleh memblokir percakapan pengguna lain (maksimal 4 percakapan diproses bersamaan secara default).
  - Tugas kebersihan chat (pengarsipan dan pembersihan 24 jam) dijalankan secara asinkron di latar belakang agar tidak menambah latensi respons stiker.
- **NFR-003 — Ketersediaan (Availability):** Bot harus mampu pulih secara otomatis dari gangguan jaringan sementara melalui mekanisme rekoneksi berulang dan menjaga sesi tetap tersimpan di antara proses restart.
- **NFR-004 — Keamanan & Privasi Data (Security & Privacy):**
  - Kredensial sesi autentikasi disimpan secara lokal dan tidak boleh dipublikasikan ke repositori kode.
  - Berkas media sementara yang diunduh untuk keperluan konversi wajib segera dihapus setelah proses selesai.
  - Riwayat chat di akun bot dibersihkan secara berkala setiap 24 jam ketidakaktifan.
- **NFR-005 — Kegunaan (Usability):** Pesan bantuan, status, peringatan, dan error disajikan dalam bahasa yang ringkas, jelas, serta bebas dari karakter emoji.

---

## 10. Kebutuhan Antarmuka Pengguna (UI/UX Requirements)
- **Platform Target:**
  - **Pengguna Akhir:** Aplikasi WhatsApp (Android, iOS, Desktop, Web).
  - **Administrator:** Antarmuka baris perintah (terminal) untuk penautan awal dan pemantauan log.
- **Alur Interaksi & Umpan Balik:**
  - Bot menandai pesan masuk sebagai telah dibaca (*read receipt*) dan menampilkan indikator "sedang mengetik" (*composing*) selama pemrosesan berlangsung, lalu menghentikannya (*paused*) setelah selesai.
  - Pesan `/help` diformat menggunakan penebalan dan daftar terstruktur bawaan WhatsApp agar mudah dibaca di layar ponsel.
  - Pesan kesalahan disampaikan dalam satu baris yang langsung menjelaskan penyebabnya (misalnya ukuran video melebihi 16 MB).

---

## 11. Kebutuhan Data (Data Requirements)
- **Entitas Data Utama:**
  1. **Sesi Autentikasi:** Menyimpan kredensial akun tertaut dan kunci enkripsi komunikasi agar bot tidak perlu melakukan penautan ulang setiap kali dijalankan.
  2. **Status Percakapan (Chat State):** Menyimpan peta identitas pengirim beserta cap waktu aktivitas pertama (*firstSeen*), aktivitas terakhir (*lastActivity*), waktu pembersihan terakhir (*lastClearedAt*), status arsip, dan referensi pesan terakhir untuk keperluan pembersihan 24 jam.
  3. **Berkas Media Sementara:** Menampung salinan media video/stiker secara sementara selama proses konversi berlangsung.
- **Siklus Hidup Data:**
  - Data sesi bertahan hingga administrator melakukan reset atau akun keluar (*logout*).
  - Data status percakapan diperbarui setiap ada pesan masuk/keluar yang valid dan disimpan secara atomik agar tahan terhadap penghentian mendadak.
  - Berkas media sementara dihapus segera setelah konversi berhasil atau gagal.

---

## 12. Kriteria Penerimaan (Acceptance Criteria)
1. **Penautan & Rekoneksi:** Bot dapat ditautkan melalui QR Code maupun Pairing Code, tetap terhubung setelah restart tanpa menautkan ulang, dan otomatis tersambung kembali ketika koneksi terputus (selain *logout*).
2. **Stiker Statis:** Mengirim gambar atau membalas gambar dengan `/sticker` atau `/stiker` menghasilkan stiker 512×512 dengan rasio asli terjaga, latar transparan, dan metadata pack tersemat.
3. **Stiker Statis dari Video:** Mengirim atau membalas video dengan `/sticker` menghasilkan stiker statis dari frame pertama video.
4. **Stiker Animasi:** Mengirim atau membalas video (≤ 16 MB) dengan `/vsticker 5` menghasilkan stiker animasi 512×512 (*center-crop*) berdurasi 5 detik dengan ukuran ≤ 1 MB. Input durasi > 10 detik otomatis dipangkas ke 10 detik disertai peringatan.
5. **Validasi & Error Handling:** Video > 16 MB ditolak dengan pesan error satu baris; gambar tanpa perintah dibalas dengan petunjuk penggunaan; pesan grup/siaran/sendiri diabaikan.
6. **Rate Limit & Antrean:** Permintaan dari beberapa pengguna diproses paralel (maksimal 4 bersamaan), sedangkan permintaan dari pengguna yang sama diproses berurutan; permintaan melebihi 20/menit diabaikan diam-diam.
7. **Kebersihan Chat:** Kontak baru diarsipkan otomatis di sisi bot, dan chat yang tidak aktif ≥ 24 jam dibersihkan dari sisi bot pada siklus pembersihan berikutnya tanpa menghapus chat di sisi pengguna.

---

## 13. Ketergantungan dan Integrasi (Dependencies & Integrations)
- **Platform Pesan WhatsApp:** Sebagai kanal komunikasi utama untuk penerimaan pesan, pengiriman stiker, status kehadiran (*presence*), pengarsipan, dan pembersihan chat.
- **Sistem Pemrosesan Media Lokal:** Kemampuan pengubahan ukuran, pemotongan (*cropping*), ekstraksi frame, dan penyematan metadata untuk format gambar dan video.
- **Konfigurasi Lingkungan:** Variabel konfigurasi opsional untuk menyesuaikan metode autentikasi, nomor telepon, nama pack, penerbit, batas laju, batas konkurensi, masa retensi chat, dan interval pembersihan.

---

## 14. Risiko dan Pertimbangan (Risks & Considerations)
- **Sinkronisasi Kunci Status Aplikasi:** Fitur pengarsipan otomatis dan pembersihan chat 24 jam bergantung pada ketersediaan kunci sinkronisasi status dari layanan WhatsApp. Jika sinkronisasi tertunda, fitur kebersihan chat akan menunggu hingga kunci tersedia.
- **Ketidaksesuaian Perilaku Saat Ini vs. Spesifikasi Rasio Gambar:** Perilaku implementasi gambar non-persegi saat ini masih meregangkan gambar (*stretch/fill*), sehingga perlu penyesuaian agar sesuai dengan kebutuhan resmi pada PRD ini (*contain* dengan latar transparan).
- **Keterbatasan Layanan Pihak Ketiga:** Perubahan protokol atau kebijakan anti-spam dari penyedia layanan pesan dapat memengaruhi stabilitas sesi atau pengiriman stiker.

---

## 15. Pertimbangan Masa Depan (Future Considerations)
Fitur-fitur berikut belum termasuk dalam rilis saat ini dan dapat dipertimbangkan di masa mendatang:
- Konfigurasi proses berjalan di latar belakang (*keep-alive* / *process manager*).
- Penambahan perintah kustomisasi nama pack/penerbit langsung oleh pengguna melalui chat.
- Penyempurnaan sistem pencatatan (*logging*) terstruktur.
- Dukungan daftar izin (*allowlist*) apabila bot ingin dibatasi hanya untuk nomor tertentu.

---

## 16. Glosarium (Glossary)
- **Direct Message (DM):** Percakapan pribadi satu-lawan-satu antara pengguna dengan nomor bot.
- **Pairing Code:** Kode numerik yang digunakan untuk menautkan perangkat pendamping ke akun WhatsApp utama tanpa memindai QR Code.
- **Quoted Media:** Media (gambar/video) dari pesan sebelumnya yang dibalas (*reply*) oleh pengguna.
- **Metadata Pack (EXIF):** Informasi identitas yang tertanam di dalam berkas stiker berisi nama paket stiker (*Pack Name*) dan nama penerbit (*Publisher*).
- **Contain:** Metode penyesuaian ukuran gambar ke dimensi 512×512 dengan mempertahankan rasio aspek asli dan mengisi ruang kosong dengan latar transparan.
- **Center-Crop:** Metode pemotongan video dari bagian tengah untuk menghasilkan rasio persegi 1:1 (512×512).
- **Rate Limiting:** Pembatasan jumlah permintaan yang diizinkan dalam rentang waktu tertentu untuk mencegah penyalahgunaan atau beban berlebih.
- **Bot-Side Chat Clear:** Penghapusan riwayat pesan percakapan yang hanya terjadi pada perangkat/akun bot, sementara riwayat di perangkat pengguna tetap tersimpan.
