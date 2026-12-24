# Tugas pemilik yang tertunda

Hal yang hanya bisa dilakukan pemilik proyek: akun, server sungguhan, HP, dan rahasia. Semuanya dikerjakan sekaligus saat uji akhir, setelah collector, watcher, dan aplikasi selesai. Pengembangan tidak menunggu daftar ini. Setiap tahap yang menghasilkan langkah manual baru menambahkannya di sini.

## Persiapan

Bisa disiapkan kapan saja sebelum uji akhir.

| # | Yang disiapkan | Dipakai untuk |
|---|---|---|
| P1 | VPS percobaan Ubuntu (sudah ada) | Collector, Tahap 2 dan 6 |
| P2 | VPS kedua untuk watcher, idealnya beda provider atau lokasi | Tahap 3 dan seterusnya |
| P3 | Subdomain untuk watcher, misalnya `watcher.example.com`, dengan record `A` ke P2 | HTTPS lewat Caddy |
| P4 | Bot Telegram dari @BotFather dan chat ID tujuan | Alert, Tahap 3 |
| P5 | HP Android yang bisa memasang APK dari luar Play Store | Aplikasi, Tahap 6 dan seterusnya |
| P6 | Akun Tailscale, dipasang di VPS percobaan, laptop, dan HP (opsional) | Kriteria Tailscale Tahap 6 |
| P7 | Proyek Firebase; langkahnya disiapkan di Tahap 8 | Push, Tahap 8 |
| P8 | Akun Healthchecks.io gratis (opsional, bisa diganti layanan serupa) | Mengawasi watcher, Tahap 4 |

## Uji yang tertunda

| Tahap | Langkah | Kirim balik |
|---|---|---|
| 2 | Pasang collector rilis terbaru di P1 dengan `sudo aveska install --key "..."`, biarkan jalan minimal sehari | Output `sudo aveska doctor` (baris RAM dan CPU) |
| 3 | Ikuti `07-panduan-watcher.md` langkah 1 sampai 8 di P2 dengan P3 dan P4 (sejak Tahap 4 dipasang dengan `install --domain`) | Output `sudo aveska-watcher doctor` dan `sudo aveska doctor`, serta konfirmasi pesan `[KRITIS]` dan `[PULIH]` masuk Telegram |
| 4 | Ikuti langkah 9 panduan dengan P8, lalu `sudo systemctl stop aveska-watcher` selama 10 menit dan nyalakan lagi | Konfirmasi Healthchecks.io mengirim pemberitahuan watcher mati dan pulih |
| 4 | `curl https://<P3>/healthz` dari laptop | Jawaban `ok` |
| 6 | Impor key HP, tambahkan P1 lewat IP publik di aplikasi | Tangkapan layar data VPS di HP |
| 6 | Tambahkan P1 lewat IP Tailscale (butuh P6) | Tangkapan layar data VPS di HP |
| 7 | Pasang APK baru di P5 (data Tahap 6 ikut pindah). Dari HP kosong atau VPS kedua: buat key di HP, ikuti wizard Tambah VPS sampai tersimpan, hanya dengan aplikasi dan terminal | Tangkapan layar data VPS di HP |
| 7 | Di HP kedua (atau HP yang sama setelah instal ulang), pilih "Collector sudah ada" untuk P1, jalankan `sudo aveska key add "..."` | Tangkapan layar data VPS di HP kedua dan output `aveska key list` |
| 7 | Ganti key di Setelan: daftarkan key baru di setiap VPS, tes, pakai, lalu jalankan `sudo aveska key remove ...` | Konfirmasi data tetap tampil sepanjang proses |
| 7 | Nyalakan Kunci biometrik, tutup aplikasi lebih dari 30 detik, buka lagi | Konfirmasi aplikasi meminta sidik jari atau kunci layar |

## Tahap berikutnya

Diisi saat tahapnya selesai. Yang sudah diketahui dari `06-tahapan.md`:

- Tahap 8: langkah Firebase (P7); push masuk saat aplikasi ditutup.
- Tahap 10: berjalan seminggu di VPS sendiri; rekan memasang dari panduan; keystore APK dicadangkan di tempat aman; baru setelah itu server client, dengan izin.

## Opsional, dengan hati-hati

Menutup port SSH publik setelah Tailscale berjalan: ikuti urutan di `01-arsitektur.md` bagian Tailscale dan penutupan port SSH. Ini mengubah firewall server, jadi hanya dikerjakan sendiri oleh pemilik dengan konsol darurat provider siap.
