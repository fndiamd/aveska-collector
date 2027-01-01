# Watcher: aveska-watcher

Satu binary Go untuk satu pemilik. Dipasang di VPS yang **berbeda** dari server yang dipantau, idealnya juga beda provider atau lokasi.

## Perintah

```
aveska-watcher serve
sudo aveska-watcher server token <id> [--name NAMA]   buat atau ganti token VPS; ditampilkan sekali
sudo aveska-watcher server list
sudo aveska-watcher server remove <id>
sudo aveska-watcher doctor
sudo aveska-watcher test-telegram
sudo aveska-watcher install --domain watcher.example.com
sudo aveska-watcher pair            tampilkan kode sekali pakai, berlaku 10 menit
sudo aveska-watcher devices
sudo aveska-watcher revoke <id>
sudo aveska-watcher backup <file>
```

Semua perintah tersedia sejak Tahap 4. `serve` membaca pengaturan dari environment yang diisi systemd; perintah lain membaca `/etc/aveska-watcher/env` langsung, jadi jalankan dengan sudo. Perintah yang menulis database sebagai root mengembalikan pemilik file ke `aveska-watcher`.

- `install --domain` membuat user `aveska-watcher`, `/etc/aveska-watcher/env` (`root:root` 600) kalau belum ada, binary, dan unit systemd, lalu menyalakan service. Mendukung `--dry-run` dan aman diulang. File env yang sudah ada tidak diubah kecuali `PUBLIC_URL`. Caddy tetap dipasang sendiri.
- `pair` menampilkan kode 6 angka, alamat `PUBLIC_URL`, dan batas waktunya.
- `devices` menampilkan id, nama, waktu terakhir terlihat, dan apakah push aktif. `revoke d3` mencabut satu HP.
- `backup` menulis salinan database yang konsisten (`VACUUM INTO`) dengan izin 600. File env, termasuk token Telegram, tidak ikut.

## Komponen

| Komponen | Tugas |
|---|---|
| API | Heartbeat, event, konfigurasi, dan alert |
| Checker | Cek URL tiap 60 detik dengan jeda acak dan batas paralel |
| Rules | Menilai aturan dan siklus alert di `02-kontrak-data.md` |
| Notifier | Telegram dan FCM, masing-masing dengan antrean dan kirim ulang |
| SQLite | Konfigurasi, status, riwayat cek, dan alert |

Checker mencatat status HTTP, waktu respons, jenis error (`dns`, `tls`, `timeout`, `connect`, `http`), dan masa berlaku sertifikat. Timeout 10 detik, maksimal 3 redirect, isi respons dibatasi 64 KB. Setelah 3 redirect, jawaban terakhir dinilai apa adanya. Status sukses 200-399. Kirim header `Cache-Control: no-cache` supaya CDN tidak menutupi masalah.

- URL yang dicek adalah `url` app ditambah `healthPath`, misalnya `https://data.example.com` dan `/up` menjadi `https://data.example.com/up`.
- Setiap cek membuka koneksi baru, jadi DNS, TCP, dan TLS ikut terukur. Waktu respons dihitung sampai header jawaban diterima.
- Masa berlaku sertifikat diambil dari handshake TLS pertama, yaitu milik host yang diatur.
- Setiap app dicek sekitar tiap 60 detik dengan jeda acak sampai 10 detik, paling banyak 8 cek bersamaan. Daftar app dibaca ulang dari konfigurasi tiap 30 detik dan langsung setelah aplikasi menyimpan konfigurasi.

Riwayat cek disimpan 30 hari, alert 90 hari.

## Pemasangan

Langkah lengkap ada di `07-panduan-watcher.md`. Unit systemd dan contoh file env ada di `deploy/`. Ringkasnya:

1. Arahkan subdomain ke VPS watcher.
2. Pasang Caddy untuk HTTPS otomatis. Buka port 80 dan 443.

   ```
   watcher.example.com {
       reverse_proxy 127.0.0.1:8080
   }
   ```

3. Unduh `aveska-watcher` dari GitHub Releases dan cocokkan checksum.
4. Jalankan `sudo aveska-watcher install --domain watcher.example.com`.
5. Isi `/etc/aveska-watcher/env` (`root:root` 600):

   ```
   LISTEN=127.0.0.1:8080
   PUBLIC_URL=https://watcher.example.com
   TELEGRAM_BOT_TOKEN=
   TELEGRAM_CHAT_ID=
   TIMEZONE=Asia/Jakarta
   HEALTHCHECK_URL=
   NET_CHECK=
   FCM_PROJECT_ID=
   FCM_CREDENTIALS=
   ```

   `PUBLIC_URL` diisi `install`. `TIMEZONE` dipakai sampai aplikasi menyimpan konfigurasi. `HEALTHCHECK_URL` dan `NET_CHECK` dijelaskan di bagian pengawasan watcher dan `02-kontrak-data.md`. `FCM_PROJECT_ID` dan `FCM_CREDENTIALS` dijelaskan di bagian push. `DB` mengganti lokasi database (bawaan `/var/lib/aveska-watcher/watcher.db`). `TELEGRAM_API_URL` dan `FCM_API_URL` hanya untuk tes.

6. Jalankan `sudo systemctl restart aveska-watcher`, lalu `aveska-watcher doctor`.
7. Jalankan `sudo aveska-watcher pair` dan masukkan kodenya di aplikasi.

systemd membaca file env sebagai root sebelum menurunkan hak akses ke user `aveska-watcher`.

Tailscale juga bisa dipakai tanpa domain publik, tetapi semua VPS dan HP harus berada di tailnet yang sama. Untuk server client, HTTPS publik biasanya lebih praktis.

## Telegram

1. Buat bot lewat @BotFather.
2. Kirim satu pesan ke bot, lalu ambil chat ID.
3. Isi token dan chat ID di file env.

## Push lewat FCM

Aplikasi terikat ke satu proyek Firebase, yaitu proyek pembuat APK. Watcher mengirim lewat FCM HTTP v1 langsung ke token HP, tanpa topic dan tanpa SDK: watcher menandatangani JWT dengan kunci service account, menukarnya dengan token OAuth (scope `firebase.messaging`), lalu menyimpan token itu sampai 5 menit sebelum habis. Langkah lengkapnya ada di `09-panduan-firebase.md`.

- `FCM_PROJECT_ID`: ID proyek Firebase pembuat APK. Kosong berarti push mati.
- `FCM_CREDENTIALS`: file kunci service account (bawaan `/etc/aveska-watcher/fcm.json`), milik `root:aveska-watcher` dengan izin 640 supaya service bisa membacanya. File ini tidak ikut `backup` dan tidak boleh masuk repo.
- **Watcher kamu**: buat service account khusus di proyek itu dengan role Firebase Cloud Messaging API Admin.
- **Watcher rekan**: rekan membuat service account di proyek Google Cloud miliknya. Kamu memberi role yang sama ke **alamat email** service account itu di proyek Firebase-mu, jadi tidak ada file key yang dibagikan. `FCM_PROJECT_ID` tetap ID proyekmu.
- Rekan juga bisa memakai Telegram saja atau membangun APK dengan proyek Firebase sendiri.

Role itu mengizinkan pengiriman ke aplikasi, jadi berikan hanya ke orang yang dipercaya dan cabut saat tidak dipakai.

Setiap pesan alert diantrekan untuk setiap HP yang sudah mengirim token lewat `PUT /v1/device/push`. Token yang dinyatakan `UNREGISTERED` oleh FCM dihapus. Telegram tetap jalan bersama push, atau hanya sebagai cadangan kalau `notify.telegram` dimatikan di aplikasi: pesan masuk Telegram kalau push tidak diterima FCM dalam 2 menit. Kalau file kredensial tidak terbaca saat `serve` mulai, push mati, Telegram tetap jalan, dan `doctor` menyebut penyebabnya.

## Siapa yang mengawasi watcher?

`/healthz` menjawab `503` kalau aturan tidak dinilai lebih dari 90 detik atau database tidak menjawab, jadi watcher yang hidup tetapi macet tetap ketahuan. Pakai salah satu:

- **Ping keluar.** Isi `HEALTHCHECK_URL` dengan URL ping layanan heartbeat seperti Healthchecks.io. Watcher memanggilnya tiap menit selama sehat. Kalau watcher mati, macet, atau VPS-nya putus, ping berhenti dan layanan itu mengirim alert lewat email atau Telegram. Ini cara yang disarankan.
- **Saling mengawasi.** Kalau kamu dan rekan sama-sama punya watcher, tambahkan `https://watcher-rekan.example.com/healthz` sebagai app di konfigurasi milikmu, dan sebaliknya. Tiga kegagalan berturut-turut mengirim alert `critical` seperti app lain.
- **Timer di VPS lain.** Satu VPS milikmu mengecek `/healthz` lewat timer dan mengirim Telegram setelah 3 kali gagal. Jangan taruh token Telegram di VPS client.

`doctor` memberi peringatan kalau `HEALTHCHECK_URL` kosong.

## Tes wajib

- Semua transisi alert dengan jam palsu, tanpa `sleep`.
- Jam tenang melewati tengah malam dan zona waktu Asia/Jakarta.
- Warning yang aktif 2 hari menghasilkan 2 pengingat harian; restart, mute, dan jam tenang tidak menggandakannya.
- Watcher restart tidak menandai semua VPS mati atau mengirim ulang alert lama.
- Heartbeat terlambat, dobel, dan jam VPS yang tidak tepat. Waktu terima watcher yang dipakai untuk menilai mati.
- Token VPS A tidak bisa mengirim data untuk VPS B. Token HP yang dicabut langsung ditolak.
- Kode pairing hanya bisa dipakai sekali dan percobaannya dibatasi.
- `PUT /v1/config` dengan revisi lama menghasilkan `409`.
- App mati setelah 3 cek gagal berturut-turut, bukan 1.
- Endpoint HP menolak token VPS, dan endpoint VPS menolak token HP.
- Push ke beberapa HP tetap berurutan per HP saat FCM gagal sementara; token `UNREGISTERED` dihapus.
- Telegram cadangan hanya dikirim kalau push tidak sampai, dan tidak ada pesan gagal kalau Telegram sengaja tidak diatur.
