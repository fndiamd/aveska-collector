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
| Push | `firebase_messaging` |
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
| `/server/:id` | Hero, ringkasan masalah, grafik, service, app, akses SSH |
| `/app/:id` | Uptime, SSL, pengecekan, kelompok error, VPS terkait |
| `/alerts` | Filter workspace, detail, bisukan |
| `/settings` | Watcher, batas, jam tenang, notifikasi, SSH key, biometrik, pembaruan |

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

## Notifikasi

- Minta izin saat pengguna mengaktifkan push, bukan saat pertama dibuka.
- Pisahkan channel Android `critical` dan `default`.
- Ketukan notifikasi membuka detail terkait, setelah biometrik kalau aktif.

## Tes wajib

- Model Dart membaca semua file di `contracts/`.
- Tes widget untuk kartu normal, perlu dicek, mati, dan nama sangat panjang.
- Golden test mode terang dan gelap untuk layar utama dan detail.
- Ukuran teks sistem 200%, layar lebar 360, dan TalkBack.
- Host key berubah selalu memblokir query.
- Alur tambah VPS dari awal sampai tersimpan dengan repository palsu.
