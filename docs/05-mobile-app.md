# Aplikasi mobile Flutter

Android dulu, dengan kode yang tetap siap iOS. Acuan visual: `design/index.html`. Buka di browser lebar untuk melihat padanan widget Flutter di samping layar.

## Library

Pakai versi stabil terbaru saat mulai, lalu kunci lewat `pubspec.lock`.

| Kebutuhan | Pilihan |
|---|---|
| State | `flutter_riverpod` |
| Navigasi | `go_router` |
| SSH | `dartssh2` (sudah seri 4.x; contoh lama untuk 2.x bisa berbeda) |
| Private key | `flutter_secure_storage` |
| Membuat Ed25519 | `cryptography` atau yang setara, lalu ubah ke format OpenSSH |
| Biometrik | `local_auth` |
| Data lokal | `drift` |
| HTTP | `http` atau `dio` |
| Push | `firebase_core` + `firebase_messaging`, tanpa plugin `google-services` |
| Grafik | `CustomPainter`; satu garis tidak perlu library grafik |

## Struktur

```
app/lib/
  main.dart
  router.dart
  theme/        aveska_tokens.dart, app_theme.dart
  widgets/      komponen bersama
  data/
    models/     cocok dengan contracts/
    ssh/        koneksi, host key, key store
    watcher/    klien API
    local/      database
    repos/      ServerRepo, AppRepo, AlertRepo, WorkspaceRepo
  features/
    monitor/ server_detail/ app_detail/ alerts/ settings/ add_server/ add_app/
```

Layar hanya mengenal repository. Setiap repository punya versi palsu yang membaca `contracts/`, jadi UI bisa selesai sebelum server siap.

## Komponen dari prototipe

| Fungsi di prototipe | Widget |
|---|---|
| `ResourceCard`, `ServerCard`, `AppCard` | `ResourceCard` + `MetricColumn`, dipakai VPS dan app |
| Pill workspace | `WorkspacePill` |
| Tab ikon | `CategoryTabs` |
| `RackArt`, `BrowserArt` | `RackHero`, `BrowserHero`; hanya di detail |
| `Tips` | `AdviceList` |
| `LineChart` | `MetricChart` |
| `InfoRow`, `NavRow`, `SwitchRow` | `ListTile` dengan tema bersama |
| `Pick` | `ChoiceTile` |
| `Dock` | `Scaffold.bottomNavigationBar` |
| Sheet | `showModalBottomSheet` dengan kerangka `AppSheet` |

Font Figtree dibundel sebagai aset. Pakai gaya desainnya saja; jangan memakai logo atau font Airbnb.

## Layar

| Rute | Isi |
|---|---|
| `/monitor` | Workspace, tab Semua/Dicek/VPS/App, yang bermasalah di atas |
| `/server/:id` | Hero, ringkasan masalah, grafik, service, pembaruan sistem, app, akses SSH |
| `/app/:id` | Uptime, SSL, pengecekan, kelompok error, VPS terkait |
| `/alerts` | Filter workspace, detail, bisukan |
| `/settings` | Watcher, batas, jam tenang, notifikasi, pengingat harian, SSH key, biometrik, pembaruan |

### Tambah VPS

1. Pilih SSH key atau Tailscale.
2. Isi nama, workspace, alamat, port, dan user.
3. Collector sudah ada atau belum.
4. Tampilkan perintah pemasangan atau pendaftaran key. Sediakan Salin dan Bagikan, karena perintah biasanya dijalankan dari PC.
5. Tes koneksi, cocokkan sidik jari, lalu simpan.

### Tambahan yang belum ada di prototipe

- Kartu kosong pertama kali: buat SSH key saat aplikasi baru dipasang.
- Setelah VPS tersimpan dan watcher terhubung, tampilkan perintah `aveska watcher add` beserta tokennya sekali.
- Form app: pilih nama app dari collector supaya error, queue, dan scheduler terhubung ke URL yang benar.
- Pairing watcher memakai kode, bukan hanya alamat.
- Keadaan loading, offline, host key berubah, dan versi collector terlalu lama.

## Koneksi SSH

- Satu koneksi per VPS selama aplikasi di depan. Setiap query memakai channel baru. Tutup saat aplikasi ke belakang.
- Batasi koneksi paralel, misalnya 4. Beri timeout 10 detik dan jeda ulang yang makin panjang.
- `onVerifyHostKey` wajib diisi. Tanpa itu, `dartssh2` menerima semua host key.
- Simpan jenis key dan fingerprint SHA256. Kalau berubah, blokir dan tampilkan nilai lama dan baru. Pengguna harus menyetujui secara sadar; jangan ada tombol "abaikan" sekali ketuk di layar utama.
- Tampilkan data terakhir beserta umurnya saat VPS tidak terjangkau.
- Mode Tailscale: kalau timeout, ingatkan untuk mengaktifkan Tailscale. Aplikasi tidak mengatur VPN.

| Kegagalan | Pesan |
|---|---|
| Timeout | Server tidak menjawab. Cek alamat, port, atau firewall. |
| Autentikasi | Key HP ini belum terdaftar di server. |
| Host key berubah | Identitas server berubah. Koneksi dihentikan. |
| Collector tidak ada | SSH terhubung, tetapi collector belum terpasang. |

## SSH key

- Default dibuat di HP. Buat Ed25519, simpan private key di penyimpanan aman, dan tampilkan hanya public key.
- Impor dari PC menerima file OpenSSH, termasuk yang memakai passphrase. Hapus salinan sementara setelah selesai.
- Penggantian key: buat key baru, daftarkan dan tes di setiap VPS, baru hapus key lama. Simpan keduanya selama proses. Ini memperbaiki alur prototipe yang langsung mengganti key.
  - Key baru disimpan terpisah sebagai key tertunda. Polling tetap memakai key lama.
  - Tes per VPS membuka koneksi sendiri dengan key baru, menjalankan `version`, dan tetap mencocokkan host key yang dipin.
  - Hasil tes disimpan per sidik jari key baru. Tombol "Pakai key baru" aktif setelah semua VPS lolos.
  - Setelah berpindah, aplikasi menampilkan `sudo aveska key remove <sidik jari key lama>`.
- Android: kecualikan penyimpanan key dari backup otomatis.
- Tes keabsahan public key hasil aplikasi dengan `ssh-keygen -l -f`.

## Kunci biometrik

- Mati secara default. Menyalakannya meminta satu kali buka kunci yang berhasil.
- Diminta saat aplikasi dibuka dan saat kembali setelah minimal 30 detik di belakang, supaya membagikan perintah tidak mengunci aplikasi.
- Sidik jari, wajah, atau kunci layar HP diterima. Kalau HP tidak lagi punya kunci layar, kunci biometrik dimatikan supaya pemilik tidak terkunci.

## Data lokal dan watcher

- Workspace, VPS, app, host key, pengaturan HP, dan hasil tes penggantian key disimpan di database lokal (drift). Private key hanya di penyimpanan aman HP.
- Konfigurasi dan host key versi Tahap 6 (file JSON dan penyimpanan aman) dipindah ke database saat aplikasi pertama dibuka.
- Dengan watcher, konfigurasi selain host key dan private key disinkronkan lewat `PUT /v1/config`. Saat ganti HP, pulihkan konfigurasi lalu daftarkan key baru.
- Status di kartu: data SSH untuk VPS yang terjangkau, watcher untuk uptime dan kondisi terakhir VPS yang mati.
- Menghapus VPS dari aplikasi tidak menghapus collector di server.

## Watcher di aplikasi

- **Pairing.** Setelan → Pasang watcher: alamat `https://`, kode 6 angka dari `sudo aveska-watcher pair`, dan nama HP. Token HP disimpan di penyimpanan aman, alamat dan `deviceId` di database. Putuskan menghapus token dan alamat; data lokal tetap.
- **Setelah pairing.** Kalau konfigurasi watcher masih revisi 0, aplikasi mengirim konfigurasi HP. Kalau HP belum punya VPS atau app, konfigurasi watcher langsung dipakai (HP baru). Kalau keduanya berisi, pengguna memilih **Pakai konfigurasi watcher** atau **Kirim konfigurasi HP ini**.
- **Sinkronisasi.** Setiap perubahan disimpan lokal dulu, lalu dikirim dengan `revision` terakhir dari watcher. Perubahan yang belum terkirim ditandai dan dicoba lagi saat aplikasi dibuka, saat menyegarkan, atau saat perubahan berikutnya. `409` berarti HP lain mengubah konfigurasi: perubahan yang tertunda diterapkan ulang di atas konfigurasi terbaru lalu dikirim lagi, paling banyak 3 kali. Kalau perubahan tertunda sudah hilang karena aplikasi ditutup, Setelan menampilkan pilihan yang sama seperti setelah pairing. Saat tidak ada perubahan tertunda, konfigurasi watcher dengan revisi lebih baru menggantikan salinan lokal.
- **HP baru.** Konfigurasi pulih tanpa host key dan private key. Setiap VPS meminta persetujuan sidik jari host seperti saat menambah VPS, dan menampilkan `sudo aveska key add "..."` untuk key HP baru.
- **Status.** `GET /v1/state` disimpan di database. Kalau watcher tidak terjangkau, data terakhir dipakai beserta umurnya; kegagalan watcher tidak menghentikan pembacaan SSH.
- **Token VPS.** Detail VPS → Hubungkan ke watcher memanggil `POST /v1/servers/{id}/token` dan menampilkan sekali `sudo aveska watcher add <alamat> --token-stdin` beserta tokennya, dengan Salin dan Bagikan. Token tidak disimpan di HP.
- **Alert.** Daftar dari `GET /v1/alerts` dengan halaman berikutnya lewat `nextBefore`; bisukan 30 menit atau bunyikan lagi. `409` berarti alert sudah pulih dan daftar dimuat ulang.
- **Riwayat app.** Detail app menampilkan uptime dan waktu respons 24 jam, 7 hari, dan 30 hari dari `GET /v1/apps/{id}/history`.
- **Tanpa watcher.** Semua layar SSH tetap jalan. Alert, riwayat uptime, dan token VPS menampilkan ajakan memasang watcher.

## Pembaruan sistem

- Detail VPS menampilkan jumlah update keamanan dan total, tanda perlu reboot, dan waktu cek terakhir. Ketuk untuk melihat nama paket dan perintah `sudo apt update && sudo apt upgrade` dengan tombol Salin. Aplikasi tidak menjalankan perintah apa pun di server.
- Daftar paket yang lebih tua dari 7 hari atau belum pernah diambil ditandai dengan saran mengecek `apt-daily.timer`.
- Kartu VPS di Monitor menampilkan label "Update keamanan" atau "Perlu reboot". Label ini tidak mengubah status kartu.
- Collector lama tanpa field `packages` menampilkan ajakan memperbarui collector. `packages` yang `null` berarti server tidak memakai apt atau cek pertama belum selesai.

## Notifikasi

- Minta izin saat pengguna mengaktifkan push, bukan saat pertama dibuka.
- Pisahkan channel Android `critical` (Alert kritis) dan `default` (Alert lain). Channel dibuat di `MainActivity` sebelum pesan pertama.
- Ketukan notifikasi membuka detail terkait, setelah biometrik kalau aktif. Data push dijelaskan di `02-kontrak-data.md`.
- Push mendaftar dengan Firebase Installation ID (`register()` dan `onRegistered`, diaktifkan di `AndroidManifest.xml`), karena token FCM sudah deprecated. ID itu dikirim lewat `PUT /v1/device/push` dan dikirim ulang setiap kali berubah.
- Konfigurasi Firebase dibaca dari `--dart-define-from-file=firebase.local.json` (file tidak di-commit; dibuat dengan `dart run tool/firebase_env.dart`). APK tanpa nilai itu berjalan tanpa push, dan switch Notifikasi HP menjelaskannya.
- Switch Telegram di Setelan mengubah `notify.telegram` di konfigurasi watcher: nyala berarti setiap alert juga ke Telegram, mati berarti Telegram hanya saat push tidak sampai.
- **Pengingat harian** dan **Jam pengingat** di Setelan mengubah `remind` di konfigurasi watcher. Keduanya disembunyikan tanpa watcher.
- Kirim notifikasi uji memanggil `POST /v1/test-notification`.

## Tes wajib

- Model Dart membaca semua file di `contracts/`.
- Tes widget untuk kartu normal, perlu dicek, mati, dan nama sangat panjang.
- Golden test mode terang dan gelap untuk layar utama dan detail.
- Ukuran teks sistem 200%, layar lebar 360, dan TalkBack.
- Host key berubah selalu memblokir query.
- Alur tambah VPS dari awal sampai tersimpan dengan repository palsu.
- Klien watcher terhadap contoh di `contracts/`, sinkronisasi dengan `409`, pairing, dan pemulihan di HP baru.
- Data push dari `contracts/push.json` membuka rute yang benar.
