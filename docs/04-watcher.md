# Watcher: aveska-watcher

Satu binary Go untuk satu pemilik. Dipasang di VPS yang **berbeda** dari server yang dipantau, idealnya juga beda provider atau lokasi.

## Perintah

```
aveska-watcher serve
sudo aveska-watcher install --domain watcher.example.com
sudo aveska-watcher pair            tampilkan kode sekali pakai, berlaku 10 menit
aveska-watcher devices
sudo aveska-watcher revoke <id>
aveska-watcher doctor
aveska-watcher backup <file>
```

## Komponen

| Komponen | Tugas |
|---|---|
| API | Heartbeat, event, konfigurasi, dan alert |
| Checker | Cek URL tiap 60 detik dengan jeda acak dan batas paralel |
| Rules | Menilai aturan dan siklus alert di `02-kontrak-data.md` |
| Notifier | Telegram dan FCM, dengan kirim ulang |
| SQLite | Konfigurasi, status, riwayat cek, dan alert |

Checker mencatat status HTTP, waktu respons, jenis error (DNS, TLS, timeout, HTTP), dan masa berlaku sertifikat. Timeout 10 detik, maksimal 3 redirect, isi respons dibatasi. Status sukses 200-399 kecuali diatur lain. Kirim header `Cache-Control: no-cache` supaya CDN tidak menutupi masalah.

Riwayat cek disimpan 30 hari, alert 90 hari.

## Pemasangan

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
   TELEGRAM_BOT_TOKEN=
   TELEGRAM_CHAT_ID=
   FCM_PROJECT_ID=
   ```

6. Jalankan `sudo systemctl restart aveska-watcher`, lalu `aveska-watcher doctor`.
7. Jalankan `sudo aveska-watcher pair` dan masukkan kodenya di aplikasi.

systemd membaca file env sebagai root sebelum menurunkan hak akses ke user `aveska-watcher`.

Tailscale juga bisa dipakai tanpa domain publik, tetapi semua VPS dan HP harus berada di tailnet yang sama. Untuk server client, HTTPS publik biasanya lebih praktis.

## Telegram

1. Buat bot lewat @BotFather.
2. Kirim satu pesan ke bot, lalu ambil chat ID.
3. Isi token dan chat ID di file env.

## Push lewat FCM

Aplikasi terikat ke satu proyek Firebase, yaitu proyek pembuat APK. Watcher mengirim lewat FCM HTTP v1 langsung ke token HP, tanpa topic.

- **Watcher kamu**: buat service account khusus di proyek itu dengan role Firebase Cloud Messaging API Admin. Simpan kredensialnya di `/etc/aveska-watcher/`, jangan di repo.
- **Watcher rekan**: rekan membuat service account di proyek Google Cloud miliknya. Kamu memberi role yang sama ke **alamat email** service account itu di proyek Firebase-mu, jadi tidak ada file key yang dibagikan. `FCM_PROJECT_ID` tetap ID proyekmu.
- Rekan juga bisa memakai Telegram saja atau membangun APK dengan proyek Firebase sendiri.

Role itu mengizinkan pengiriman ke aplikasi, jadi berikan hanya ke orang yang dipercaya dan cabut saat tidak dipakai.

Hapus token HP kalau FCM menyatakannya tidak terdaftar. Kalau FCM gagal terus, kirim lewat Telegram.

## Siapa yang mengawasi watcher?

Pakai salah satu:

- Watcher mengirim ping ke layanan heartbeat luar seperti Healthchecks.io.
- Satu VPS milikmu mengecek `/healthz` lewat timer dan mengirim Telegram setelah 3 kali gagal. Jangan taruh token Telegram di VPS client.

## Tes wajib

- Semua transisi alert dengan jam palsu, tanpa `sleep`.
- Jam tenang melewati tengah malam dan zona waktu Asia/Jakarta.
- Watcher restart tidak menandai semua VPS mati atau mengirim ulang alert lama.
- Heartbeat terlambat, dobel, dan jam VPS yang tidak tepat. Waktu terima watcher yang dipakai untuk menilai mati.
- Token VPS A tidak bisa mengirim data untuk VPS B. Token HP yang dicabut langsung ditolak.
- Kode pairing hanya bisa dipakai sekali dan percobaannya dibatasi.
- `PUT /v1/config` dengan revisi lama menghasilkan `409`.
