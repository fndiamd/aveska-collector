# Tahapan pengerjaan

Kerjakan berurutan, satu tahap per sesi Claude Code. Tahap 5 boleh dikerjakan lebih awal, karena memakai data palsu.

| Tahap | Hasil |
|---|---|
| 0 | Kerangka repo dan CI |
| 1 | Collector membaca dan menyimpan data |
| 2 | Collector terpasang aman di VPS percobaan |
| 3 | Alert VPS mati masuk Telegram |
| 4 | Uptime app dan semua aturan dasar |
| 5 | UI Flutter lengkap dengan data palsu |
| 6 | Aplikasi membaca VPS asli |
| 7 | Tambah VPS, key, dan workspace berfungsi |
| 8 | Aplikasi terhubung ke watcher dan push |
| 9 | Deteksi login, error Laravel, dan lonjakan trafik |
| 10 | Rilis dan uji lapangan |
| 11 | Laporan update paket dan tanda reboot |
| 12 | Pengingat harian untuk warning yang belum pulih |
| 13 | Grafik interaktif |

Langkah yang hanya bisa dilakukan pemilik (server sungguhan, akun, HP) dikumpulkan di `08-tugas-pemilik.md` dan diuji sekaligus di akhir. Tahap yang kriterianya butuh langkah itu tetap dianggap selesai dari sisi kode; centangnya menunggu uji akhir.

**Versi pertama yang berguna** selesai di Tahap 7: resource terlihat di HP dan alert masuk Telegram.

## Penutup setiap tahap

```
Periksa hasil tahap ini terhadap kriteria selesai di docs/06-tahapan.md.
Jalankan semua cek di CLAUDE.md dan tunjukkan hasilnya. Sebutkan yang belum
terpenuhi atau belum bisa dites. Centang kriteria yang terbukti, lalu buat commit.
```

---

## Tahap 0: Kerangka repo

```
Baca CLAUDE.md, docs/01-arsitektur.md, dan Tahap 0 di docs/06-tahapan.md.
Buat kerangka monorepo: module Go dengan dua binary yang hanya mendukung
perintah version, proyek Flutter Android dan iOS di app/, .gitignore untuk
semua rahasia di CLAUDE.md, dan GitHub Actions untuk cek Go dan Flutter.
Pindahkan design/aveska_tokens.dart ke app/lib/theme/ dan sesuaikan
design/export_tokens.py supaya menulis ke sana. Jangan buat fitur lain.
```

- [ ] Dua binary terbangun untuk amd64 dan arm64
- [ ] `flutter analyze` lolos, termasuk file token
- [ ] CI hijau dan tidak ada rahasia di repo

## Tahap 1: Inti collector

```
Baca CLAUDE.md, docs/02-kontrak-data.md, dan docs/03-collector.md.
Kerjakan Tahap 1: pembaca CPU, RAM, disk, jaringan, load, dan service;
penyimpanan SQLite; perintah serve; serta query snapshot, history, dan
version. Tulis tes dari fixture /proc dan cocokkan output dengan contracts/.
Belum ada installer, watcher, atau pembaca log. Isi bagian yang belum ada
dengan null atau daftar kosong sesuai kontrak.
```

- [x] `snapshot` dan `history` sesuai kontrak
- [x] Query di luar daftar ditolak
- [x] Angka RAM dan disk sebanding dengan `free` dan `df`
- [x] Data lama terhapus dan database terkunci tidak mematikan proses

## Tahap 2: Pemasangan aman

```
Baca docs/01-arsitektur.md bagian keamanan dan docs/03-collector.md.
Kerjakan Tahap 2: install, uninstall, key, doctor, dan service systemd,
semuanya dengan --dry-run dan aman diulang. Buat tes integrasi di container
bersystemd dengan sshd. Buktikan key HP hanya bisa menjalankan query.
Jangan mengubah sshd_config atau firewall, cukup beri tahu admin.
Tambahkan workflow GitHub Releases dengan binary dan SHA256SUMS.
```

- [x] `ssh aveska@host snapshot` berhasil dengan key khusus
- [x] Shell, SFTP, dan port forwarding ditolak
- [x] Collector hidup lagi setelah reboot dan setelah dimatikan paksa
- [ ] Pemakaian RAM dan CPU diukur di VPS percobaan
- [x] Pasang ulang tidak menghapus key atau data; uninstall bersih

Empat kriteria yang dicentang dibuktikan oleh `test/integration/run.sh` di container Ubuntu 24.04 bersystemd dan sshd (job `integration` di CI). Reboot diuji dengan restart container. Di container, collector memakai RSS sekitar 9 MB dan CPU rata-rata 0,02%. Ukuran resmi tetap diambil dari `sudo aveska doctor` di VPS percobaan setelah collector berjalan minimal sehari.

## Tahap 3: Watcher dasar

```
Baca docs/02-kontrak-data.md dan docs/04-watcher.md. Kerjakan Tahap 3:
penyimpanan, token VPS, heartbeat, aturan VPS mati, RAM, dan disk, siklus
alert, serta Telegram. Di collector, tambahkan perintah watcher dan
pengiriman heartbeat ke beberapa watcher. Pakai jam palsu dalam tes.
Buat panduan pemasangan dengan Caddy.
```

- [x] Matikan collector: satu alert setelah sekitar 3 menit, satu pesan saat pulih
- [x] Restart watcher tidak membuat alert palsu
- [x] Dua watcher menerima heartbeat dari VPS yang sama
- [x] Token tersimpan sebagai hash

Keempatnya dibuktikan oleh `test/integration/watcher.sh` (job `watcher-integration` di CI): collector dan dua watcher di satu container Ubuntu 24.04 bersystemd, Telegram diganti server palsu. Alert masuk 191 detik setelah collector dihentikan, satu per watcher, dan satu pesan pulih saat dinyalakan. Restart satu watcher dan `kill -9` watcher lain tidak mengirim pesan apa pun selama 230 detik berikutnya. Token tidak ditemukan dalam bentuk asli di file database. Transisi alert, jeda awal, heartbeat terlambat atau dobel, dan jam VPS yang salah diuji dengan jam palsu di `internal/watcher/alerting`. Uji dengan Telegram dan domain asli belum dilakukan. `install`, `pair`, dan pengawasan watcher sendiri masuk Tahap 4.

## Tahap 4: Uptime dan aturan

```
Kerjakan Tahap 4 dari docs/04-watcher.md: checker URL, SSL, service berhenti,
penggabungan alert app saat VPS mati, jam tenang yang default mati, mute,
pairing HP, dan seluruh API untuk token HP di docs/02-kontrak-data.md.
Uji konflik revisi konfigurasi dan token yang dicabut.
```

- [x] App dinyatakan mati setelah 3 kegagalan, bukan 1
- [x] Jam tenang hanya meloloskan `critical`
- [x] Endpoint HP menolak token VPS, dan sebaliknya
- [x] Ada cara mengawasi watcher sendiri

App mati dibuktikan dua kali. `internal/watcher/alerting` memakai jam palsu: dua kegagalan tidak membuat alert, satu cek berhasil di tengah mengulang hitungan, dan kegagalan ketiga mengirim satu pesan. `test/integration/watcher.sh` mengecek URL sungguhan yang menolak koneksi; alert masuk setelah lebih dari 100 detik (tiga cek) dan hanya sekali. Jam tenang diuji dengan jam palsu di zona Asia/Jakarta melewati tengah malam: peringatan RAM, disk, dan service ditahan, alert `critical` app lolos, dan pukul 07:00 sisa alert aktif dikirim sebagai satu `[RINGKASAN]`. Workspace yang tidak dipilih dan jam tenang bawaan (mati) tetap mengirim seperti biasa. Penolakan token dibuktikan di `internal/watcher/api` untuk setiap endpoint HP, dan di tes integrasi untuk token VPS di `/v1/state`, token HP di `/v1/heartbeat`, dan token HP yang dicabut. Pengawasan watcher memakai `/healthz` yang menjawab 503 saat aturan macet atau database tidak menjawab, ditambah ping ke `HEALTHCHECK_URL` selama sehat (`internal/watcher/selfwatch`). Uji dengan akun Healthchecks.io sungguhan ada di `08-tugas-pemilik.md`.

Juga selesai di tahap ini: konflik revisi konfigurasi (`409` dengan konfigurasi terbaru), kode pairing sekali pakai dengan batas 5 percobaan dan 20 permintaan per menit, SSL hampir habis, service berhenti 2 sampel, penggabungan alert app ke alert VPS, mute, batas RAM dan disk dari konfigurasi, serta perintah `install`, `pair`, `devices`, `revoke`, dan `backup`. Aturan berbasis log (queue, scheduler, login, error, trafik) menunggu Tahap 9. Layar pairing dan sinkronisasi di aplikasi menunggu Tahap 8.

## Tahap 5: UI Flutter

```
Baca CLAUDE.md dan docs/05-mobile-app.md, lalu pelajari design/index.html.
Kerjakan Tahap 5: tema, komponen, navigasi, dan semua layar dengan
repository palsu dari contracts/. Mulai dari ResourceCard dan layar utama,
lalu berhenti dan tunjukkan tangkapan layarnya sebelum lanjut. Cocokkan
jarak, hierarki, dan alur dengan prototipe. Sertakan keadaan loading,
kosong, error, dan offline.
```

- [x] Semua layar prototipe ada, mode terang dan gelap
- [x] Kartu selebar layar dengan jarak sesuai CLAUDE.md
- [x] Aman di lebar 360 dan ukuran teks 200%
- [x] Tidak ada nilai visual yang ditulis langsung

Kalau tersedia di Claude Code-mu, pakai skill `native-mobile-ui-engineer` untuk tahap ini.

## Tahap 6: Koneksi SSH asli

```
Kerjakan Tahap 6 dari docs/05-mobile-app.md: ServerRepo lewat dartssh2,
penyimpanan key, verifikasi host key, satu koneksi per VPS, polling saat
aplikasi di depan, cache data terakhir, dan pesan kegagalan sesuai tabel.
Cek API dartssh2 versi yang dipasang. Uji dengan sshd di container.
```

- [x] Data VPS percobaan tampil di HP lewat IP publik
- [ ] VPS yang sama terbaca lewat Tailscale
- [x] Host key berubah memblokir koneksi
- [x] Koneksi ditutup saat aplikasi di belakang dan pulih saat dibuka

Data lewat IP publik dicoba di HP dengan VPS percobaan. Host key dan siklus koneksi dibuktikan oleh `test/integration/sshd_test.dart` di repo aveska (job `sshd` di CI): OpenSSH di container Ubuntu 24.04 dengan collector rilis v0.2.0 dan key terbatas seperti hasil `aveska install`. Tes widget `test/flows/ssh_flow_test.dart` memastikan koneksi ditutup saat aplikasi ke belakang dan tersambung lagi saat dibuka. Di tahap ini key HP hanya bisa diimpor dari PC dan daftar VPS disimpan di file JSON. Pembuatan key di HP dan database lokal menyusul di Tahap 7.

## Tahap 7: Pengaturan lengkap

```
Kerjakan Tahap 7: database lokal, workspace, tambah/ubah/hapus VPS dan app,
wizard lima langkah, pembuatan dan impor SSH key, penggantian key bertahap,
serta kunci biometrik. Buktikan public key hasil aplikasi diterima OpenSSH.
```

- [ ] VPS baru bisa ditambahkan dari awal hanya dengan aplikasi dan terminal
- [ ] Jalur "collector sudah ada" berhasil dengan HP kedua
- [x] Private key tidak muncul di log, backup, atau tangkapan data watcher
- [x] Penggantian key tidak memutus akses

Dibuktikan di repo aveska. `test/security/private_key_test.dart`: file database tidak memuat bagian apa pun dari private key, termasuk saat penggantian key berjalan; isi `PUT /v1/config` tidak memuat key atau sidik jari; kode aplikasi tidak menulis log; Android mengecualikan data aplikasi dari backup dan pemindahan perangkat. Job `sshd` di CI (`test/integration/sshd_test.dart`, OpenSSH dan collector rilis v0.2.0): key buatan aplikasi dibaca `ssh-keygen -l` dan `ssh-keygen -y` dengan hasil yang sama, didaftarkan lewat `aveska key add`, lalu dipakai login. Penggantian key diuji penuh: key baru ditolak sebelum didaftarkan sementara pembacaan tetap jalan dengan key lama, lolos setelah didaftarkan, lalu key lama dihapus dengan `aveska key remove` dan tidak bisa login lagi, tanpa ada pembacaan yang gagal. Jalur HP kedua disimulasikan dengan key kedua yang didaftarkan lewat `aveska key add` sementara key pertama tetap membaca. Kedua kriteria yang belum dicentang menunggu uji di VPS dan HP sungguhan (`08-tugas-pemilik.md`).

## Tahap 8: Watcher di aplikasi dan push

```
Kerjakan Tahap 8: pairing, sinkronisasi konfigurasi dengan penanganan 409,
daftar alert, mute, riwayat uptime, jam tenang, token VPS, dan FCM di
aplikasi serta watcher. Telegram tetap menjadi cadangan. Siapkan daftar
langkah Firebase yang harus saya lakukan sendiri.
```

- [ ] Push masuk saat aplikasi ditutup dan membuka detail yang benar
- [ ] VPS mati menampilkan kondisi terakhir
- [ ] Aplikasi tetap berguna tanpa watcher
- [ ] Konfigurasi pulih di HP baru tanpa private key lama

Watcher mengirim push lewat FCM HTTP v1 ke Firebase Installation ID setiap HP, dengan antrean dan kirim ulang sendiri; Telegram tetap jalan bersama push atau hanya sebagai cadangan (`notify.telegram`). Aplikasi memasangkan watcher dengan kode, menyinkronkan konfigurasi dengan penanganan `409`, menampilkan alert, mute, riwayat uptime, jam tenang, dan token VPS. Tes: `internal/watcher/notify/push_test.go` dan `cmd/aveska-watcher/push_test.go` (FCM palsu, Telegram cadangan, token tidak terdaftar), `test/watcher/watcher_repos_test.dart` (pairing, `409`, HP baru, watcher tidak terjangkau), dan `test/push/push_flow_test.dart` (ketukan push membuka detail). Keempat kriteria dicoba di HP dengan proyek Firebase sungguhan; langkahnya ada di `09-panduan-firebase.md` dan `08-tugas-pemilik.md`.

## Tahap 9: Deteksi anomali

```
Kerjakan Tahap 9 dari docs/03-collector.md: login SSH, OOM, error Laravel
dan WordPress, tanda queue dan scheduler, serta statistik nginx. Kerjakan
satu sumber sampai selesai sebelum pindah. Sensor data sebelum disimpan dan
uji rotasi log. Lonjakan trafik terakhir, karena butuh data pembanding.
```

- [x] Log dari `sshd` dan `sshd-session` terbaca
- [x] Error yang sama menjadi satu kelompok dan data sensitif tersensor
- [x] Log besar tidak menaikkan CPU secara berarti
- [x] Lonjakan trafik diuji dengan log buatan, bukan menyerang server

Sumber dikerjakan berurutan: login SSH, OOM, error app dengan tanda queue dan scheduler, nginx, lalu lonjakan trafik. journald dibaca lewat `journalctl -o json` dengan cursor; file log lewat `internal/logtail` yang menyimpan inode, posisi, dan checksum 256 byte pertama, lalu menangani rotasi, truncate, file yang belum ada, dan baris yang belum selesai (`logtail_test.go`). Kejadian dikirim ke watcher lewat antrean event di SQLite (`internal/events`), dan watcher menilai aturan login IP baru, lonjakan login gagal, OOM, error app baru, queue dan scheduler, 5xx, serta lonjakan trafik (`internal/watcher/alerting`).

Bukti per kriteria:

- Tes integrasi CI (`test/integration/run.sh`, Ubuntu 24.04 bersystemd): login `deploy` sungguhan dan tiga login gagal dengan key asing terbaca dari journald; entri `sshd-session` ditulis ke journal yang sama dengan `logger`, karena OpenSSH 9.6 di Ubuntu 24.04 belum memisahkan prosesnya. Fixture log lama dan baru ada di `internal/logread/testdata/ssh-*.txt`.
- `internal/applog`: pesan yang hanya beda angka, UUID, atau nilai dalam kutip mendapat fingerprint sama; email, token, password, dan query string disensor sebelum disimpan, dan stack trace tidak disimpan. Tes integrasi menulis error Laravel berisi email lalu memastikan `errors portal` mengembalikan satu kelompok dengan `[email]`.
- Setiap file dibaca maksimal 4 MB per sampel. `BenchmarkNginxReaderBudget` memproses satu jatah penuh, SQLite termasuk, dalam sekitar 61 ms di laptop pengembang, jadi sekitar 0,1% satu core per menit pada log tersibuk; parser Laravel sekitar 49 MB/s. Pemakaian di VPS sungguhan dicek dengan `doctor` (`08-tugas-pemilik.md`).
- `TestTrafficSpikeFromSyntheticLog` menulis access log buatan seminggu (2 request per menit) lalu ledakan 6.500 request; baseline baru muncul setelah 7 hari dan ledakan memenuhi syarat aturan. `internal/watcher/alerting/traffic_test.go` menguji batas 5x dan 1.000 per menit.

Aplikasi menampilkan bagian Trafik 1 jam dan IP gagal terbanyak di detail VPS; alert baru memakai bentuk alert yang sudah ada.

## Tahap 10: Rilis dan uji lapangan

```
Kerjakan Tahap 10: tinjau keamanan semua input dan rahasia, tulis panduan
pasang, perbarui, dan hapus, buat rilis bertag, serta bangun APK bertanda
tangan. Buat daftar uji lapangan. Jangan memasang apa pun di server client.
```

- [ ] Berjalan seminggu di VPS sendiri tanpa alert palsu yang mengganggu
- [ ] Rekan bisa memasang sendiri hanya dari panduan
- [x] Pembaruan binary mempertahankan data dan konfigurasi (`test/integration/upgrade.sh` di CI: collector v0.2.0 ke build baru, dan watcher; uji di VPS sungguhan ada di `08-tugas-pemilik.md`)
- [ ] Keystore APK dicadangkan di tempat aman
- [ ] Baru setelah itu dipasang di server client, dengan izin

## Tahap 11: Laporan update paket

```
Kerjakan Tahap 11: collector melaporkan update paket dan tanda reboot di
Debian dan Ubuntu lewat simulasi apt tanpa memasang apa pun, watcher memberi
alert update keamanan dan perlu reboot, dan aplikasi menampilkannya.
```

- [x] Jumlah update dan update keamanan dihitung benar dari keluaran `apt-get` Ubuntu 24.04 dan Debian 12 (fixture di `internal/packages/testdata`)
- [x] `apt-get` yang hilang, gagal, atau macet tidak menahan sampel, dan hasil lama bertahan setelah restart (`internal/packages`)
- [ ] Simulasi apt jalan di dalam unit systemd asli dan jumlahnya sama dengan hitungan root (`test/integration/run.sh`, menunggu CI)
- [x] Alert update keamanan dan perlu reboot muncul sekali, judulnya ikut jumlah terbaru, dan pulih sendiri (`internal/watcher/alerting/packages_test.go`)
- [x] Aplikasi membedakan collector lama, server tanpa data, dan daftar paket yang basi
- [ ] Dicoba di VPS sendiri (`08-tugas-pemilik.md`)

## Tahap 12: Pengingat harian

```
Kerjakan Tahap 12: warning yang belum pulih diingatkan sekali sehari dalam
satu pesan, dengan jam yang bisa diatur dari aplikasi.
```

- [x] Warning yang aktif 2 hari menghasilkan tepat 2 pengingat, lalu satu pesan pulih (`internal/watcher/alerting/daily_test.go`)
- [x] Restart watcher, mute, dan jam tenang tidak menggandakan atau menghilangkan pengingat
- [x] Konfigurasi lama tanpa `remind` memakai nilai bawaan, dan jam yang salah ditolak
- [x] Setelan di aplikasi tersinkron ke watcher dan disembunyikan tanpa watcher
- [ ] Dicoba dengan watcher sendiri (`08-tugas-pemilik.md`)

## Tahap 13: Grafik interaktif

Belum dikerjakan. Rinciannya ditulis saat tahap ini dimulai.

## Ditunda

Restart service dari HP, ekspor konfigurasi terenkripsi, widget layar utama, pemantauan container Docker, dan rilis iOS.
