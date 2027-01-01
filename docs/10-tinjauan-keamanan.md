# Tinjauan keamanan Tahap 10

Tinjauan semua input dan rahasia sebelum rilis v0.3.0, 25 Desember 2026. Kode yang ditinjau: aveska-collector `main` setelah Tahap 9 (1f64c80) dan aveska `main` (ebad873). Perbaikan ada di branch `tahap-10` kedua repo.

Yang dilindungi, dari yang paling penting:

1. Private key HP. Siapa pun yang memegangnya bisa membaca data monitoring setiap VPS yang mendaftarkan key itu.
2. Server yang dipantau. Collector tidak boleh menjadi jalan masuk ke shell atau ke file yang bukan urusannya.
3. Token watcher (`vps_`, `dev_`), token bot Telegram, dan service account Firebase.
4. Isi log yang dikirim ke HP dan watcher: password, token, dan email harus tersensor.

## Input

| Jalur | Dari siapa | Pemeriksaan | Hasil |
|---|---|---|---|
| `aveska query` lewat SSH | Pemegang key HP | Baris dari `SSH_ORIGINAL_COMMAND`, maksimal 128 byte, hanya `[a-z0-9-]` dan spasi tunggal, dicocokkan dengan daftar tetap. Tidak pernah lewat shell. Key memakai `restrict,command=...` | Aman. Tes integrasi membuktikan shell, PTY, SFTP, scp, forwarding, dan perintah sisipan ditolak |
| Public key di `install` dan `key add` | Admin VPS | Karakter kontrol ditolak, opsi di depan key ditolak, blob dicek per tipe, RSA minimal 3072 bit, komentar dibersihkan ke `[A-Za-z0-9@._+-]` | Aman |
| File log app (Laravel, WordPress, PHP) | User web server, yang bisa menulis folder log | Baris dibatasi panjangnya dan disensor | **Diperbaiki (C1)** |
| Log nginx dan journald | Pengunjung web dan sistem | Parser memakai fixture, baris disensor, ukuran baca per sampel dibatasi 4 MiB | Aman |
| Keluaran `apt-get -s` dan `/run/reboot-required.pkgs` (Tahap 11) | Repo paket yang dipasang admin, dan root | Perintah dan argumen tetap tanpa shell, tanpa root, 60 detik, maksimal 2 MB. Nama paket dicocokkan dengan pola nama Debian dan dibatasi 50; stderr disensor sebelum masuk log. Tes: `internal/packages` | Aman. Collector tidak bisa memasang paket atau reboot |
| `POST /v1/heartbeat`, `POST /v1/events` | Collector dengan token `vps_` | Server ditentukan dari token, bukan dari isi. Body maksimal 256 KiB, nilai persen, trafik, dan jumlah update paket dicek, maksimal 100 event, id event `[A-Za-z0-9_-]{1,64}` | Aman |
| `POST /v1/pair` | Siapa pun di internet | Kode 6 angka, berlaku 10 menit, sekali pakai, hilang setelah 5 salah, 20 permintaan per menit untuk semua pengirim. Peluang tebakan acak lolos sebelum kode hangus: 5 dari 1.000.000 | Aman; lihat risiko R2 |
| Endpoint HP (`/v1/config`, `/v1/state`, dan lainnya) | HP dengan token `dev_` | Token `vps_` ditolak, token dicari lewat hash SHA-256. Konfigurasi divalidasi lengkap (id, nama, URL tanpa user dan password, batas jumlah) | Aman; lihat risiko R1 |
| Server HTTP watcher | Internet lewat Caddy | Mendengar di `127.0.0.1:8080`. Timeout header 10 detik, baca dan tulis 30 detik, idle 120 detik | Aman |
| Alamat watcher di aplikasi | Pengguna | Hanya https, tanpa user dan password | **Diperbaiki (A1)** |
| Jawaban watcher ke aplikasi | Watcher atau perantara | JSON dicek bentuknya; redirect | **Diperbaiki (A2)** |
| Private key yang ditempel di aplikasi | Pengguna | Field dan clipboard dikosongkan setelah impor | **Diperbaiki (A3)** |

## Rahasia

| Rahasia | Disimpan di | Pemeriksaan | Hasil |
|---|---|---|---|
| Private key HP | Penyimpanan aman Android (Keystore), tidak ikut cadangan (`allowBackup=false`, aturan ekstraksi data) | Tidak pernah dicetak; `toString` objek key hanya menampilkan fingerprint; ganti key memakai slot sekarang dan slot baru | Aman |
| Sidik jari host | Database aplikasi | Koneksi ditolak saat sidik jari berubah | Aman |
| Token HP `dev_` | Penyimpanan aman HP; watcher hanya menyimpan hash | 256 bit acak; dicabut dengan `revoke` | Aman |
| Token VPS `vps_` | `/etc/aveska/config.json` `root:aveska` 640; watcher menyimpan hash | Dibaca lewat `--token-stdin`, tidak pernah dicetak; heartbeat tidak mengikuti redirect dan wajib https | Aman |
| Token bot Telegram | `/etc/aveska-watcher/env` `root:root` 600 | Dihapus dari pesan error (`url.Error` dibuka, lalu token diganti `<token>`) | Aman |
| Service account Firebase | File `root:aveska-watcher` 640 | `doctor` gagal kalau file terbaca semua user; isi tidak pernah dicetak | Aman |
| Keystore APK | `C:\Users\User\.aveska\` di laptop pemilik, di luar repo | `key.properties`, `*.jks`, dan `*.keystore` di-ignore git | Dicadangkan pemilik (`12-rilis-apk.md`) |
| Isi log | Database collector, HP, watcher | `internal/redact` menyensor nilai `password`, `token`, `secret`, `api_key` dan sejenisnya, kredensial di URL, header `Authorization`, dan email | Aman |

## Temuan yang diperbaiki

**C1. Collector mengikuti symlink di folder log.** User web server biasanya bisa menulis `storage/logs` atau `wp-content`. Dengan membuat `laravel-2099-01-01.log` sebagai symlink ke `/var/log/auth.log`, isinya ikut terbaca, karena collector anggota grup `adm`. Baris yang cocok pola error lalu dikirim ke HP (sudah disensor). Perbaikan: `LaravelLog` memakai `Lstat` dan melewati symlink. `logtail` menolak symlink dengan `Lstat` dan membuka file dengan `O_NOFOLLOW`, lalu `doctor` menulis "file log berupa symlink". Tes: `TestSymlinkIsRefused`, `TestLaravelLogSkipsSymlink`.

**C2. Sandbox systemd bisa lebih ketat.** Unit collector kini juga memakai `PrivateDevices`, `ProtectKernelTunables`, `ProtectKernelModules`, `ProtectKernelLogs`, `ProtectControlGroups`, `ProtectClock`, `RestrictNamespaces`, `RestrictRealtime`, `RestrictSUIDSGID`, `LockPersonality`, `MemoryDenyWriteExecute`, `SystemCallArchitectures=native`, dan `RestrictAddressFamilies`. Watcher mendapat tambahan yang sama. Unit baru terpasang saat pembaruan karena `install` menulis ulang unit dan me-restart service. Tes integrasi menjalankan keduanya di systemd sungguhan.

**A1. Aplikasi menerima alamat watcher `http://`.** Setiap permintaan membawa token HP, jadi alamat http membocorkannya ke jaringan. Android 9 ke atas sudah memblokir cleartext, tetapi validasi tidak boleh bergantung pada itu. Sekarang hanya `https://` yang diterima, sesuai teks di formulir.

**A2. Klien watcher mengikuti redirect.** Redirect ke host lain bisa membawa header `Authorization`. Sekarang `followRedirects = false`, dan jawaban 3xx menjadi kegagalan.

**A3. Lembar impor key bisa tertangkap screenshot.** Private key yang ditempel tampil di layar dan di pratinjau aplikasi terbaru. Sekarang `FLAG_SECURE` aktif selama lembar Impor SSH key terbuka.

## Risiko yang diterima

**R1. Watcher mengecek URL apa pun yang disimpan HP.** Pemegang token HP bisa menyuruh watcher mengecek alamat internal seperti `127.0.0.1` atau metadata provider. Jawabannya tidak dikembalikan, hanya status naik atau turun dan waktu respons. Token HP hanya dimiliki pemilik watcher, jadi ini dibiarkan.

**R2. Batas pairing berlaku untuk semua pengirim sekaligus.** Orang lain bisa menghabiskan 20 percobaan per menit sehingga pairing pemilik tertunda. Akibatnya hanya menunggu satu menit atau membuat kode baru, tanpa kebocoran.

**R3. Collector membaca semua log yang terbaca grup `adm` dan `systemd-journal`.** Ini dibutuhkan untuk log SSH, OOM, dan nginx. Collector hanya mengirim ringkasan dan baris error yang sudah disensor.

**R4. Pemegang key HP bisa membaca semua data monitoring VPS itu.** Itu memang tujuannya. Kalau HP hilang, cabut key dengan `sudo aveska key remove` di setiap VPS dan `sudo aveska-watcher revoke` di watcher.

**R5. Cadangan database watcher berisi hash token dan konfigurasi.** Hash tidak bisa dipakai untuk masuk, tetapi konfigurasi memuat nama dan URL app. Simpan cadangan seperti data pribadi.

## Yang tidak diubah

- Konfigurasi SSH dan firewall server tidak disentuh. `install` hanya memberi tahu kalau `AllowUsers` atau sejenisnya menghalangi.
- Tidak ada perintah jarak jauh, restart service, atau AI di collector.

## Ulangi tinjauan ini

Lakukan lagi setiap kali ada jalur input atau rahasia baru. Untuk perubahan kecil, cukup tambahkan barisnya di tabel di atas bersama tes yang membuktikannya.
