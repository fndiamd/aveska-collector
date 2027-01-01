# Kontrak data v1

Contoh lengkap ada di `contracts/`. File itu dipakai sebagai data tes di Go dan Dart.

## Aturan umum

- JSON UTF-8. Setiap respons punya `v: 1`.
- Waktu dalam Unix detik UTC. Persen 0-100. Ukuran dalam byte. Kecepatan dalam byte per detik.
- Nilai yang tidak bisa dibaca bernilai `null`, bukan `0`.
- Field baru boleh ditambah tanpa mengubah `v`. Klien mengabaikan field yang tidak dikenal.

## Query lewat SSH

Aplikasi menjalankan perintah ini sebagai user `aveska`. Hanya daftar ini yang diterima.

| Perintah | Isi | Contoh |
|---|---|---|
| `snapshot` | Host, resource, service, keamanan, update paket, daftar app | `snapshot.json` |
| `history <metric> <range>` | Data grafik, maksimal 288 titik | `history.json` |
| `errors <app>` | Kelompok error 24 jam terakhir | `errors.json` |
| `version` | Versi collector dan kontrak | `version.json` |

- `metric`: `cpu`, `ram`, `disk`, `net`
- `range`: `1h`, `24h`, `7d`, dengan `stepSec` 60, 300, dan 2100 (60, 288, dan 288 titik)
- `unit`: `percent` untuk `cpu`, `ram`, `disk`; `bytesPerSec` untuk `net`, yaitu jumlah terima dan kirim
- Titik dimulai di kelipatan `stepSec`. Titik terakhir berisi bucket yang sedang berjalan. Bucket tanpa data tidak dikirim.
- Persen dibulatkan satu desimal dan bisa tertulis tanpa koma, misalnya `23` atau `0`. Klien membaca semua angka sebagai `num`.
- `app`: nama dari daftar `apps` di `snapshot`, pola `[a-z0-9-]{1,40}`

Error keluar sebagai JSON di stdout dengan exit code bukan nol:

```json
{"v": 1, "error": {"code": "unknown_command", "message": "Perintah tidak dikenal"}}
```

Kode: `unknown_command`, `invalid_argument`, `not_found`, `unavailable`.

- `unknown_command`: perintah kosong, tidak ada di daftar, atau kata pertamanya memuat karakter di luar `[a-z0-9-]`.
- `invalid_argument`: jumlah argumen salah, nilai di luar daftar, atau ada spasi ganda, tab, dan karakter lain.
- `unavailable`: collector belum menyimpan sampel atau database tidak bisa dibaca.

**Keamanan.** `security` dibaca dari journald (`sshd` dan `sshd-session`). `failedLogins24h` adalah jumlah percobaan gagal 24 jam terakhir: setiap baris `Failed <metode>`, ditambah koneksi yang ditutup sebelum login (`[preauth]`) tanpa baris `Failed`. `topFailedIp` adalah IP dengan percobaan gagal terbanyak dalam 24 jam, `null` kalau tidak ada. `lastLogin` adalah login berhasil terakhir, termasuk riwayat journald 30 hari yang dibaca saat collector pertama dipasang. Login user `aveska` (aplikasi sendiri) tidak dihitung. Kalau journald tidak terbaca, ketiganya `null`.

**App.** `apps` berisi app dari `sudo aveska app add`. `queueSeenAt` dan `schedulerSeenAt` adalah waktu ubah file `storage/framework/aveska-queue` dan `aveska-schedule` (khusus Laravel), `null` kalau file belum ada. `errors24h` adalah jumlah error 24 jam terakhir, `null` kalau log app tidak terbaca. `errors <app>` menjawab `not_found` untuk nama yang tidak ada di `apps`.

**Error.** `errors <app>` berisi kelompok yang muncul dalam 24 jam terakhir, terbanyak dulu, maksimal 100. `count` dihitung dalam 24 jam itu, `firstAt` adalah pertama kali kelompok itu terlihat. `fingerprint` 12 karakter hex dari jenis, pesan tanpa angka, UUID, dan nilai dalam kutip, serta lokasi. `message` contoh pesan terakhir, satu baris, maksimal 300 karakter, sudah disensor. `location` adalah file asal tanpa `.php` (frame pertama di luar `vendor/`), atau `plugin:<nama>` dan `theme:<nama>` untuk WordPress.

Yang dihitung sebagai error: Laravel tingkat `ERROR` ke atas; PHP `Fatal error`, `Parse error`, dan exception yang tidak tertangkap. Warning, notice, dan deprecated diabaikan.

**Trafik.** `traffic` dihitung dari access log nginx untuk 60 menit terakhir, `null` kalau tidak ada access log yang terbaca. `status` berisi jumlah per kelas status. `topIps` dan `topPaths` maksimal 5, terbanyak dulu; path tanpa query string dan dipotong 200 karakter. Keduanya disimpan di memori, jadi setelah collector menyala ulang hanya menghitung sejak saat itu; per menit maksimal 1.000 IP dan 1.000 path diingat.

**Update paket.** `packages` adalah hasil simulasi `apt-get` terakhir di Debian dan Ubuntu. Nilainya `null` kalau `apt-get` tidak ada atau cek belum pernah berhasil; collector lama tidak mengirim field ini.

- `checkedAt` adalah waktu cek terakhir yang berhasil. Kalau cek berikutnya gagal, hasil lama tetap dikirim.
- `listsUpdatedAt` adalah waktu ubah terbaru dari `/var/lib/apt/lists` dan file di dalamnya. Folder ikut dihitung karena apt memberi setiap file tanggal terbitnya, bukan tanggal unduhnya. `null` kalau daftar paket belum pernah diambil, sehingga 0 update tidak berarti apa-apa.
- `upgradable` menghitung semua paket yang akan dipasang, termasuk paket baru seperti kernel. `security` adalah bagian yang berasal dari sumber `-security`.
- `securityNames` dan `rebootPackages` maksimal 50 nama, urut abjad. Keduanya `[]` kalau kosong.
- `rebootRequired` dibaca setiap sampel dari `/run/reboot-required`. Ubuntu membuat file itu; di Debian file itu hanya ada kalau ada paket yang membuatnya, misalnya `unattended-upgrades`.

Polling cukup memakai `snapshot` pada satu koneksi SSH yang tetap terbuka. Data berubah tiap 60 detik, jadi `sampledAt` ditampilkan sebagai waktu data, bukan waktu polling.

## API watcher

Semua lewat HTTPS dengan `Authorization: Bearer <token>`.

### Token VPS

| Endpoint | Fungsi |
|---|---|
| `POST /v1/heartbeat` | Ringkasan tiap 60 detik, lihat `heartbeat.json` |
| `POST /v1/events` | Kejadian seperti login atau error baru, lihat `events.json` |

Setiap event punya `id` unik. Watcher mengabaikan `id` yang sudah diterima, jadi collector aman mengirim ulang.

Token VPS berbentuk `vps_` diikuti 43 karakter base64url (256 bit acak). Watcher hanya menyimpan hash SHA-256-nya. VPS pengirim ditentukan dari token, bukan dari isi permintaan, jadi token VPS A tidak bisa mengirim data untuk VPS B. Token dibuat dari aplikasi lewat `POST /v1/servers/{id}/token` atau dengan `sudo aveska-watcher server token <id>`.

- `POST /v1/heartbeat` menjawab `204` tanpa isi. Isi dibatasi 256 KB.
- Watcher memakai waktu terimanya sendiri untuk menilai VPS mati, bukan `sampledAt`. Heartbeat yang terlambat atau dobel tetap menandai VPS hidup, tetapi nilainya hanya dipakai kalau `sampledAt` lebih baru dari yang tersimpan.
- Heartbeat memuat `traffic` dari access log nginx, `null` kalau tidak ada: jumlah request dan respons 5xx dalam 5 menit penuh terakhir (menit yang sedang berjalan tidak ikut), serta `baselinePerMin`, yaitu rata-rata request per menit pada jam yang sama (UTC) selama 7 hari sebelumnya. `baselinePerMin` bernilai `null` sampai collector punya data 7 hari.
- Heartbeat memuat `packages` tanpa daftar nama, `null` dengan syarat yang sama seperti di `snapshot`. `checkedAt` harus lebih dari 0, dan `upgradable` serta `security` harus 0 sampai 100.000; selain itu dijawab `400`.
- `POST /v1/events` menjawab `204`. Maksimal 100 event per permintaan. `id` 1-64 karakter `[A-Za-z0-9_-]`. Event dengan `type` yang tidak dikenal diabaikan, jadi collector yang lebih baru tetap diterima.

| `type` | `data` | Kapan dikirim |
|---|---|---|
| `ssh_login` | `user`, `ip`, `newIp` | Setiap login SSH berhasil, kecuali user `aveska`. `newIp` bernilai `true` kalau IP itu belum terlihat login berhasil dalam 90 hari, termasuk riwayat journald 30 hari saat collector pertama dipasang |
| `ssh_failed_burst` | `ip`, `count`, `windowSec` | Lebih dari 20 percobaan gagal dari satu IP dalam 5 menit; paling sering sekali per 30 menit per IP |
| `oom_kill` | `process`, `pid` | Kernel mematikan proses karena kehabisan memori |
| `app_error_new` | `app`, `fingerprint`, `type`, `message`, `location` | Fingerprint error belum pernah terlihat dalam 30 hari; maksimal 5 per app per sampel |

Collector menyimpan event di SQLite (maksimal 1.000, paling lama 24 jam) dan mengirimnya berurutan ke setiap watcher, maksimal 100 per permintaan. Pengiriman yang gagal diulang dengan jeda 30 detik yang berlipat dua sampai 30 menit. Watcher baru hanya menerima event sejak ia ditambahkan.
- Gagal dijawab dengan JSON yang sama seperti error query: `{"v": 1, "error": {"code": "...", "message": "..."}}`. Kode di bawah berlaku untuk semua endpoint watcher.

| Kode | HTTP | Arti |
|---|---|---|
| `unauthorized` | 401 | Token tidak ada, salah, dicabut, atau jenisnya salah; kode pairing salah |
| `invalid_argument` | 400 | Bukan JSON, `v` bukan 1, atau nilai di luar batas |
| `not_found` | 404 | Alamat, VPS, app, atau alert tidak dikenal |
| `conflict` | 409 | Alert sudah pulih saat di-mute |
| `too_large` | 413 | Isi lebih dari 256 KB |
| `too_many_requests` | 429 | Percobaan pairing lebih dari 20 per menit |
| `unavailable` | 503 | Watcher sedang bermasalah, atau Telegram belum diatur untuk notifikasi uji |

### Token HP

| Endpoint | Fungsi |
|---|---|
| `POST /v1/pair` | Tukar kode pairing dengan token HP; satu-satunya endpoint HP tanpa token; lihat `pair.json` |
| `GET /v1/config` | Ambil konfigurasi, berguna saat ganti HP |
| `PUT /v1/config` | Simpan konfigurasi, lihat `config.json` |
| `POST /v1/servers/{id}/token` | Buat atau ganti token VPS; ditampilkan sekali; lihat `server-token.json` |
| `GET /v1/state` | Status terakhir semua VPS dan app, lihat `state.json` |
| `GET /v1/apps/{id}/history?range=24h` | Riwayat uptime dan waktu respons; lihat `app-history.json` |
| `GET /v1/alerts?before=<id>&limit=50` | Daftar alert, terbaru dulu; lihat `alerts.json` |
| `POST /v1/alerts/{id}/mute` | `{"v": 1, "minutes": 30}`; `0` untuk membunyikan lagi |
| `PUT /v1/device/push` | Simpan token FCM |
| `POST /v1/test-notification` | Kirim notifikasi uji |

`GET /healthz` publik. Jawabannya `ok`, atau `503` dengan alasan singkat kalau aturan tidak dinilai lebih dari 90 detik atau database tidak menjawab.

Token HP berbentuk `dev_` diikuti 43 karakter base64url dan disimpan sebagai hash, sama seperti token VPS. Awalan menentukan jenisnya: token VPS ditolak di endpoint HP dan token HP ditolak di endpoint VPS, keduanya dengan `401`. Token yang dicabut dengan `sudo aveska-watcher revoke <id>` langsung ditolak di permintaan berikutnya.

**Pairing.** `sudo aveska-watcher pair` membuat kode 6 angka yang berlaku 10 menit dan sekali pakai. Kode baru menggantikan kode lama. Setelah 5 kode salah, kode yang aktif dihapus. `POST /v1/pair` dibatasi 20 permintaan per menit untuk semua pengirim. `deviceName` 1-60 karakter. Jawaban berisi `deviceId` (`d` diikuti angka) dan token HP, yang hanya dikirim sekali.

**Konfigurasi.** Sebelum aplikasi menyimpan apa pun, `GET /v1/config` menjawab konfigurasi bawaan dengan `revision: 0`, jam tenang mati, batas 90 dan 80, `notify.telegram` `true`, pengingat harian nyala pukul 09:00, dan daftar kosong. `PUT /v1/config` menyertakan `revision` terakhir yang diketahui. Kalau sama dengan milik watcher, konfigurasi disimpan dengan `revision` bertambah satu dan dijawab `200` dengan isi tersimpan. Kalau berbeda, watcher menjawab `409` dengan isi sama seperti `GET /v1/config`, jadi perubahan dari HP lain tidak tertimpa. Field yang tidak dikenal watcher ikut disimpan dan dikembalikan apa adanya.

Watcher memeriksa: `v` 1, zona waktu dikenal, jam tenang `HH:MM` dengan mulai dan selesai berbeda, jam pengingat `HH:MM`, batas RAM dan disk 10-99, id `[A-Za-z0-9][A-Za-z0-9_-]{0,63}` tanpa dobel, setiap `workspaceId` dan `serverId` merujuk ke yang ada, nama 1-80 karakter satu baris, URL app `http` atau `https` tanpa nama pengguna dan password, dan `healthPath` kosong atau diawali `/`. Maksimal 500 workspace, VPS, dan app.

VPS dan app yang hilang dari konfigurasi baru berhenti dipantau: token, status, dan riwayat ceknya dihapus, dan alert aktifnya ditutup tanpa pesan. VPS yang didaftarkan hanya lewat `server token` di terminal tidak tersentuh. Nama VPS di pesan alert mengikuti konfigurasi.

**Pengingat harian.** `remind.daily` menyalakan pengingat untuk alert `warning` yang masih aktif, dan `remind.at` adalah jamnya di `timezone`. Field yang tidak ada berarti `true` dan `"09:00"`.

**Token VPS dari HP.** `POST /v1/servers/{id}/token` hanya untuk id yang ada di konfigurasi tersimpan; selain itu `404`. Token lama langsung tidak berlaku.

**Status.** `GET /v1/state` hanya memuat VPS yang pernah mengirim heartbeat dan app yang pernah dicek. Status `down` kalau ada alert `critical` yang `firing`, `warning` kalau ada alert lain yang `firing` atau cek terakhir app gagal, dan `ok` selain itu. `uptime24h` adalah persen cek berhasil dalam 24 jam, satu desimal. `sslExpiresAt` adalah masa berlaku sertifikat terakhir yang terbaca. `error` memakai jenis error checker: `dns`, `tls`, `timeout`, `connect`, atau `http`.

**Riwayat app.** `range` `24h`, `7d`, atau `30d`, dengan `stepSec` 3600, 21600, dan 86400. Titik dimulai di kelipatan `stepSec`. `uptime` adalah persen cek berhasil di bucket itu, `latencyMs` rata-rata cek yang berhasil atau `null`. Bucket tanpa cek tidak dikirim.

**Alert.** `id` berbentuk `al` diikuti angka. Daftar hanya memuat alert `firing` dan `resolved`; alert `pending` belum ditampilkan. `limit` 1-100. `nextBefore` berisi id untuk halaman berikutnya atau `null`. `target.type` adalah `server` atau `app`. Alert service berhenti memakai target `server` dengan nama service di judul. `mutedUntil` bernilai `null` setelah waktunya lewat.

**Mute.** `minutes` 0-10080 (7 hari). Mute menahan pengingat alert `critical`, dan pengingat harian alert `warning` kalau mute masih berlaku pada jam pengingat. Pesan pulih tetap dikirim. Jawaban `200` berisi `{"v": 1, "alert": {...}}` dengan bentuk satu alert di `alerts.json`. Alert yang sudah pulih dijawab `409`.

**Push dan uji.** `PUT /v1/device/push` menerima `{"v": 1, "token": "..."}` dan menjawab `204`; `token: null` menghapusnya. `POST /v1/test-notification` mengantrekan pesan `[TES]` ke Telegram (kalau diatur) dan ke push HP yang meminta (kalau push watcher aktif dan HP sudah mengirim token), lalu menjawab `202`. Kalau keduanya tidak ada, jawabannya `503`.

**Saluran notifikasi.** `notify.telegram` di konfigurasi bernilai `true` kalau tidak ada. `true` mengirim setiap pesan ke Telegram dan ke push. `false` menjadikan Telegram cadangan: pesan ke Telegram hanya kalau push tidak diterima FCM untuk HP mana pun dalam 2 menit, atau tidak ada HP dengan push. Kalau push watcher tidak aktif, Telegram selalu dipakai. Kalau Telegram tidak diatur, pesan hanya lewat push.

**Isi push.** Watcher mengirim pesan FCM HTTP v1 ke setiap HP yang menyalakan push, dengan target `fid`. Nilai `token` di `PUT /v1/device/push` adalah Firebase Installation ID (FID) dari `FirebaseMessaging.register()`; registration token lama sudah deprecated di FCM. Baris pertama pesan menjadi judul, sisanya isi. Channel Android `critical` dengan prioritas tinggi untuk alert `critical`, `default` untuk yang lain, termasuk pesan pulih. `tag` sama dengan id alert, jadi pesan pulih dan pengingat mengganti notifikasi sebelumnya. Field `data` (semua string):

| Field | Isi |
|---|---|
| `level` | `critical`, `warning`, `resolved`, `summary`, atau `test` |
| `alertId` | Id alert, kosong untuk ringkasan, pengingat harian, dan pesan uji |
| `targetType` | `server` atau `app`, kosong tanpa `alertId` |
| `targetId` | Id VPS atau app di konfigurasi |

Pengingat harian memakai `level` `summary`. Ketukan membuka `/server/{targetId}` atau `/app/{targetId}`, dan `/alerts` kalau `alertId` kosong. Contoh ada di `push.json`.

## Aturan alert

| Aturan | Syarat awal | Tingkat |
|---|---|---|
| VPS mati | Tidak ada heartbeat 3 menit | `critical` |
| App mati | 3 cek gagal berturut-turut | `critical` |
| Login SSH berhasil dari IP baru | Setiap kejadian (`newIp`) | `high` |
| RAM tinggi | ≥ 90% selama 5 menit | `warning` |
| Disk tinggi | ≥ 80% | `warning` |
| Service berhenti | 2 sampel berturut-turut | `warning` |
| Queue atau scheduler berhenti | Tidak ada tanda 5 menit | `warning` |
| Proses dimatikan karena OOM | Setiap kejadian | `warning` |
| Lonjakan login gagal | > 20 dari satu IP dalam 5 menit | `warning` |
| Error aplikasi baru | Fingerprint belum pernah terlihat | `warning` |
| Lonjakan error 5xx | > 5% dan minimal 20 request dalam 5 menit | `warning` |
| Lonjakan trafik | > 5x rata-rata jam yang sama 7 hari **dan** > 1.000/menit | `warning` |
| SSL hampir habis | < 14 hari | `warning` |
| Update keamanan (`updates_security`) | `security` lebih dari 0 | `warning` |
| Perlu reboot (`reboot_required`) | `rebootRequired` bernilai `true` | `warning` |

Batas RAM dan disk bisa diubah di aplikasi. Lonjakan trafik baru dinilai setelah ada data 7 hari.

### Siklus alert

`pending` → `firing` → `resolved`

- Satu alert aktif per aturan dan target. Hanya alert `critical` yang diingatkan ulang, tiap 30 menit selama masih `firing` dan tidak di-mute. Alert `warning` dikirim sekali, lalu masuk pengingat harian selama belum pulih.
- `pending` hanya dipakai aturan yang punya durasi, seperti RAM 5 menit. Kalau nilainya turun sebelum durasi habis, alert `pending` dihapus tanpa jejak. Aturan tanpa durasi langsung `firing`.
- Kirim satu pesan saat pulih. Untuk RAM dan disk, pulih setelah turun 5 poin di bawah batas supaya tidak berulang.
- Kalau VPS mati, app di VPS itu digabung ke alert VPS. Pesan VPS mati menyebut app di VPS itu. Alert app ditahan sejak VPS-nya terlambat mengirim heartbeat 90 detik, karena cek URL bisa gagal lebih dulu daripada aturan VPS mati. Kalau VPS hidup lagi dan app masih mati, alert app dikirim saat itu. Kalau app pulih bersama VPS, tidak ada pesan app.
- Setelah watcher menyala, tunggu 3 menit sebelum menilai VPS mati dan sebelum mengirim pengingat. Alert dan antrean pesan tersimpan di SQLite, jadi restart tidak mengirim ulang pesan lama.
- VPS yang belum pernah mengirim heartbeat belum dinilai.
- Pesan yang gagal dikirim diulang berurutan dengan jeda 30 detik yang berlipat dua sampai 30 menit, lalu dibuang setelah 24 jam. Telegram dan push punya antrean sendiri; urutan push dijaga per HP. Kalau FCM menjawab `QUOTA_EXCEEDED`, jeda minimal 1 menit. Token HP yang dinyatakan `UNREGISTERED` dihapus.
- Kalau cek URL gagal, watcher memastikan dulu koneksinya sendiri dengan membuka koneksi TCP ke `NET_CHECK` (bawaan `1.1.1.1:443` dan `8.8.8.8:443`, hasilnya diingat 30 detik). Kalau watcher sendiri offline, kegagalan itu tidak dihitung.
- Service berhenti memakai dua sampel heartbeat yang diterapkan berturut-turut: sampel pertama membuka alert `pending`, sampel kedua membuatnya `firing`. Service yang `active: null` tidak mengubah apa pun. Service yang hilang dari heartbeat ditutup tanpa pesan.
- Aturan dari event (login IP baru, lonjakan login gagal, OOM, error aplikasi baru) bersifat sekali kirim: alert langsung `firing` lalu ditutup tanpa pesan pulih setelah pesannya terkirim. Kalau ditahan jam tenang, alert tetap `firing` sampai dikirim dalam ringkasan. Satu alert per kejadian: subjeknya IP, nama proses, atau fingerprint.
- Error aplikasi baru dan tanda queue atau scheduler memakai target `app` kalau ada app di konfigurasi dengan `serverId` VPS itu dan `collectorApp` sama dengan nama app di collector. Kalau tidak ada, targetnya `server` dengan nama app di judul.
- Queue dan scheduler hanya dinilai setelah tandanya pernah terlihat, dengan umur dihitung dari `sampledAt`. Kalau scheduler berhenti, alert queue tidak dikirim karena penyebabnya scheduler. Pulih saat tandanya kembali baru.
- Lonjakan error 5xx dan lonjakan trafik dinilai dari `traffic` di heartbeat dan pulih saat syaratnya tidak terpenuhi lagi. Lonjakan trafik memakai rata-rata 5 menit terakhir per menit.

- Update keamanan pulih saat `security` kembali 0, dan perlu reboot pulih saat `rebootRequired` kembali `false`. Kalau jumlah update berubah, judul alert diperbarui tanpa pesan baru. Heartbeat tanpa `packages` tidak mengubah apa pun. Cek yang lebih tua dari 48 jam (`sampledAt` dikurangi `checkedAt`) tidak membuka alert baru. Update biasa tidak pernah menjadi alert.
- Judul alert SSL mengikuti sisa harinya tanpa pesan baru, supaya pengingat harian menyebut angka yang benar.

### Pengingat harian

Sekali sehari pada `remind.at`, watcher mengirim satu pesan `[PENGINGAT] {n} warning masih aktif` dengan satu baris per alert, maksimal 20 baris:

```
[PENGINGAT] 1 warning masih aktif
- Disk db-prod-1 mencapai 86% sejak 30 Des 14.10 (2 hari)
```

- Yang ikut: alert `warning` yang `firing`, sudah pernah dikirim, dan terakhir dikirim minimal 6 jam sebelum jam pengingat. Alert yang baru muncul kurang dari 6 jam sebelumnya ikut mulai hari berikutnya. Alert `critical` dan alert sekali kirim tidak ikut.
- Alert yang di-mute pada jam pengingat dilewati hari itu.
- Kalau jam pengingat jatuh di dalam jam tenang, pengingat dikirim saat jam tenang selesai. Kalau saat itu ada alert lain yang tertahan, semuanya menjadi satu `[RINGKASAN]`.
- Watcher yang mati saat jam pengingat mengirimnya setelah hidup lagi di hari yang sama. Lewat tengah malam, pengingat hari itu tidak disusulkan.
- Waktu kirim tersimpan per alert dalam transaksi yang sama dengan pesannya, jadi restart tidak mengirim ulang.

### Jam tenang

Mati secara default. Saat aktif, hanya `critical` yang dikirim untuk workspace terpilih. Alert lain tetap tercatat dan dirangkum saat jam tenang selesai, kalau masih aktif: satu alert dikirim seperti biasa, beberapa alert menjadi satu pesan `[RINGKASAN]`. Alert yang muncul dan pulih di dalam jam tenang tidak mengirim pesan apa pun. Zona waktu mengikuti konfigurasi, dan rentang boleh melewati tengah malam. VPS yang hanya didaftarkan lewat terminal tidak punya workspace, jadi tidak ikut jam tenang.
