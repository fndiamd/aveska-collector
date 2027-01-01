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
| P7 | Proyek Firebase, aplikasi Android `id.aveska.app`, dan service account watcher; langkah 1-6 di `09-panduan-firebase.md` | Push, Tahap 8 |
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
| 8 | Bangun APK dengan `--dart-define-from-file=firebase.local.json` (P7), hubungkan HP ke watcher P2 dengan kode `pair`, nyalakan Notifikasi HP, ketuk Kirim notifikasi uji | Konfirmasi notifikasi `[TES]` masuk dan output `sudo aveska-watcher doctor` (baris push) |
| 8 | Langkah 8 di `09-panduan-firebase.md`: tutup aplikasi, matikan collector P1, ketuk notifikasi `[KRITIS]` | Konfirmasi detail VPS yang benar terbuka dengan kondisi terakhir, lalu `[PULIH]` mengganti notifikasi |
| 8 | Matikan VPS percobaan P1 dari panel provider (atau `sudo poweroff`), tunggu 4 menit, buka aplikasi, lalu nyalakan lagi dari panel | Tangkapan layar kartu dan detail VPS dengan kondisi terakhir dari watcher dan umurnya |
| 8 | Di HP kedua atau setelah instal ulang: buat key baru, Pasang watcher dengan kode baru, pilih Pakai konfigurasi watcher, lalu jalankan `sudo aveska key add` yang ditampilkan dan setujui sidik jari host | Tangkapan layar daftar VPS dan app yang pulih |
| 8 | Hapus watcher dari aplikasi (Setelan → Watcher → Putuskan) | Konfirmasi data VPS tetap tampil lewat SSH |
| 9 | Pasang collector rilis Tahap 9 di P1, tunggu 2 menit, jalankan `sudo aveska doctor` | Baris `login SSH (journald) terbaca`, `OOM (journald kernel) terbaca`, dan `access log nginx` |
| 9 | Login SSH ke P1 dari jaringan lain (misalnya hotspot HP) dengan user selain `aveska` | Konfirmasi alert `[PENTING] Login SSH ... dari IP baru` masuk, dan login kedua dari IP itu tidak mengirim alert lagi |
| 9 | Kalau ada app Laravel atau WordPress di P1: `sudo aveska app add <nama> --path <folder> --type laravel|wordpress`, jalankan perintah `setfacl` dari `doctor` bila diminta, lalu isi `collectorApp` app itu di aplikasi | Output `aveska app list` dan tangkapan layar jumlah error di detail app |
| 9 | Untuk app Laravel: pasang tanda queue dan scheduler dari `03-collector.md`, lalu matikan worker queue 6 menit | Konfirmasi alert `[PERINGATAN] Queue ... berhenti` dan `[PULIH]` saat worker jalan lagi |
| 9 | Setelah collector jalan sehari dengan trafik nginx normal | Output `sudo aveska doctor` (baris CPU) dan tangkapan layar bagian Trafik 1 jam |
| 10 | Cadangkan `C:\Users\User\.aveska\aveska-upload.jks` dan `key.properties` di dua tempat terpisah, lalu cek salinannya dengan `keytool -list` (`12-rilis-apk.md`) | Konfirmasi dua lokasi cadangan dan sidik jari yang cocok (bukan file atau password-nya) |
| 10 | Pindah dari APK debug ke APK rilis, satu kali (`12-rilis-apk.md` bagian Pindah dari APK debug) | Konfirmasi data VPS tampil lagi di APK rilis |
| 10 | Pasang APK rilis versi berikutnya di atas versi sebelumnya tanpa uninstall | Konfirmasi data dan key tetap ada |
| 10 | Perbarui collector di P1 dan watcher di P2 ke v0.3.0 dengan mengulang `install` (`11-panduan-collector.md` bagian Perbarui, `07-panduan-watcher.md`) | Output `sudo aveska doctor` dan `sudo aveska-watcher doctor` setelah pembaruan, dan konfirmasi riwayat grafik masih ada |
| 10 | Jalankan daftar uji lapangan di bawah | Isian kolom Hasil |
| 11 | Perbarui watcher di P2 lalu collector di P1. Tunggu 3 menit, lalu buka detail P1 di aplikasi | Output `sudo aveska doctor` (baris update paket dan RAM) dan tangkapan layar bagian Pembaruan sistem |
| 11 | Kalau P1 punya update keamanan: pasang sendiri dengan `sudo apt update && sudo apt upgrade`, lalu reboot kalau diminta | Konfirmasi alert `update keamanan menunggu` dan `perlu reboot` masuk lalu `[PULIH]` |
| 12 | Biarkan satu warning aktif melewati jam pengingat, misalnya dengan menurunkan batas disk | Konfirmasi satu pesan `[PENGINGAT]` per hari pada jam yang dipilih |

## Daftar uji lapangan

Dimulai setelah rilis v0.3.0 dan APK rilis terpasang. Kriteria Tahap 10 di `06-tahapan.md` dicentang dari daftar ini. Kirim balik kolom Hasil, bukan rahasia atau IP asli.

### Minggu pertama di VPS sendiri

Collector v0.3.0 di P1, watcher v0.3.0 di P2, push dan Telegram menyala. Biarkan 7 hari tanpa mengubah aturan.

| # | Yang diamati | Lolos kalau | Hasil |
|---|---|---|---|
| L1 | Setiap alert yang masuk selama 7 hari, beserta penyebabnya | Tidak ada alert palsu yang mengganggu. Alert yang benar tapi terlalu sering dicatat dengan aturannya | |
| L2 | `sudo aveska doctor` di hari ke-1 dan ke-7 | RAM collector di bawah 30 MB dan CPU rata-rata di bawah 1% | |
| L3 | Restart P2 (`sudo reboot`) sekali di tengah minggu | Tidak ada `[KRITIS]` palsu untuk P1 setelah watcher menyala lagi | |
| L4 | Matikan nginx di P1 selama 3 menit (`sudo systemctl stop nginx`), lalu nyalakan | Satu alert service berhenti dan satu `[PULIH]` di Telegram dan HP, tanpa pengulangan | |
| L5 | Biarkan HP di luar jaringan semalaman (mode pesawat), lalu buka aplikasi | Data terakhir tampil dengan umurnya, lalu segar setelah online | |
| L6 | Ukuran `/var/lib/aveska/metrics.db` dan `/var/lib/aveska-watcher/watcher.db` di hari ke-7 | Masih wajar (puluhan MB atau kurang) dan tidak terus membesar tanpa batas | |
| L7 | Perbarui collector di P1 ke build yang lebih baru di hari ke-5 atau setelahnya (bisa rilis yang sama, cukup ulangi `install`) | Grafik 7 hari tetap utuh dan alert tidak muncul karena pembaruan | |

### Rekan memasang sendiri

Rekan memakai HP, VPS, dan (kalau mau) watcher miliknya sendiri. Kamu tidak membantu selain memberi tautan ke `11-panduan-collector.md`, `07-panduan-watcher.md`, dan APK rilis.

| # | Yang diamati | Lolos kalau | Hasil |
|---|---|---|---|
| R1 | Rekan memasang APK, membuat key, dan memasang collector di VPS-nya | Data VPS tampil di HP rekan, hanya dengan panduan | |
| R2 | Catat setiap langkah tempat rekan bertanya atau tersangkut | Setiap catatan diperbaiki di panduan sebelum lanjut | |
| R3 | Opsional: rekan memasang watcher dengan `07-panduan-watcher.md` | Rekan menerima `[TES]` dan alert dari watcher-nya sendiri | |
| R4 | VPS yang sama dipantau kamu dan rekan dengan key masing-masing | `aveska key list` memuat dua key, dan mencabut satu key tidak mengganggu yang lain | |

### Sebelum server client

Hanya setelah semua baris di atas lolos.

| # | Syarat | Hasil |
|---|---|---|
| K1 | Izin tertulis dari client untuk memasang collector read-only, termasuk penjelasan data yang dibaca (resource, service, log error tersensor) | |
| K2 | Keystore APK sudah dicadangkan dan dicek | |
| K3 | Cara menghapus sudah dicoba di VPS percobaan: `sudo aveska uninstall --purge` tidak menyisakan apa pun | |
| K4 | Pemasangan di server client memakai `--dry-run` dulu, dan hasilnya ditunjukkan ke client | |

## Opsional, dengan hati-hati

Menutup port SSH publik setelah Tailscale berjalan: ikuti urutan di `01-arsitektur.md` bagian Tailscale dan penutupan port SSH. Ini mengubah firewall server, jadi hanya dikerjakan sendiri oleh pemilik dengan konsol darurat provider siap.
