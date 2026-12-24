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
| `snapshot` | Host, resource, service, keamanan, daftar app | `snapshot.json` |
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

Sampai pembaca log ada (Tahap 9), semua field di `security` bernilai `null`, `apps` berupa daftar kosong, dan `errors <app>` menjawab `not_found`.

Polling cukup memakai `snapshot` pada satu koneksi SSH yang tetap terbuka. Data berubah tiap 60 detik, jadi `sampledAt` ditampilkan sebagai waktu data, bukan waktu polling.

## API watcher

Semua lewat HTTPS dengan `Authorization: Bearer <token>`.

### Token VPS

| Endpoint | Fungsi |
|---|---|
| `POST /v1/heartbeat` | Ringkasan tiap 60 detik, lihat `heartbeat.json` |
| `POST /v1/events` | Kejadian seperti login atau error baru, lihat `events.json` |

Setiap event punya `id` unik. Watcher mengabaikan `id` yang sudah diterima, jadi collector aman mengirim ulang.

Token VPS berbentuk `vps_` diikuti 43 karakter base64url (256 bit acak). Watcher hanya menyimpan hash SHA-256-nya. VPS pengirim ditentukan dari token, bukan dari isi permintaan, jadi token VPS A tidak bisa mengirim data untuk VPS B. Sampai API HP ada (Tahap 4), token dibuat dengan `sudo aveska-watcher server token <id>`.

- `POST /v1/heartbeat` menjawab `204` tanpa isi. Isi dibatasi 256 KB.
- Watcher memakai waktu terimanya sendiri untuk menilai VPS mati, bukan `sampledAt`. Heartbeat yang terlambat atau dobel tetap menandai VPS hidup, tetapi nilainya hanya dipakai kalau `sampledAt` lebih baru dari yang tersimpan.
- Gagal dijawab dengan JSON yang sama seperti error query: `{"v": 1, "error": {"code": "...", "message": "..."}}`. Kode: `unauthorized` (401, token tidak ada, salah, atau dicabut), `invalid_argument` (400, bukan JSON, `v` bukan 1, `sampledAt` kosong, atau persen di luar 0-100), `too_large` (413), `not_found` (404), `unavailable` (503).

### Token HP

| Endpoint | Fungsi |
|---|---|
| `POST /v1/pair` | Tukar kode pairing dengan token HP; satu-satunya endpoint HP tanpa token; lihat `pair.json` |
| `GET /v1/config` | Ambil konfigurasi, berguna saat ganti HP |
| `PUT /v1/config` | Simpan konfigurasi, lihat `config.json` |
| `POST /v1/servers/{id}/token` | Buat atau ganti token VPS; ditampilkan sekali |
| `GET /v1/state` | Status terakhir semua VPS dan app, lihat `state.json` |
| `GET /v1/apps/{id}/history?range=24h` | Riwayat uptime dan waktu respons; lihat `app-history.json` |
| `GET /v1/alerts?before=<id>&limit=50` | Daftar alert, terbaru dulu; lihat `alerts.json` |
| `POST /v1/alerts/{id}/mute` | `{"minutes": 30}`; `0` untuk membunyikan lagi |
| `PUT /v1/device/push` | Simpan token FCM |
| `POST /v1/test-notification` | Kirim notifikasi uji |

`GET /healthz` publik dan hanya mengembalikan `ok`.

`PUT /v1/config` menyertakan `revision` terakhir yang diketahui. Kalau berbeda, watcher menjawab `409` dengan konfigurasi terbaru supaya perubahan dari HP lain tidak tertimpa.

## Aturan alert

| Aturan | Syarat awal | Tingkat |
|---|---|---|
| VPS mati | Tidak ada heartbeat 3 menit | `critical` |
| App mati | 3 cek gagal berturut-turut | `critical` |
| Login SSH berhasil dari IP baru | Setiap kejadian | `high` |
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

Batas RAM dan disk bisa diubah di aplikasi. Lonjakan trafik baru dinilai setelah ada data 7 hari.

### Siklus alert

`pending` → `firing` → `resolved`

- Satu alert aktif per aturan dan target. Hanya alert `critical` yang diingatkan ulang, tiap 30 menit selama masih `firing` dan tidak di-mute. Alert lain dikirim sekali.
- `pending` hanya dipakai aturan yang punya durasi, seperti RAM 5 menit. Kalau nilainya turun sebelum durasi habis, alert `pending` dihapus tanpa jejak. Aturan tanpa durasi langsung `firing`.
- Kirim satu pesan saat pulih. Untuk RAM dan disk, pulih setelah turun 5 poin di bawah batas supaya tidak berulang.
- Kalau VPS mati, app di VPS itu digabung ke alert VPS.
- Setelah watcher menyala, tunggu 3 menit sebelum menilai VPS mati dan sebelum mengirim pengingat. Alert dan antrean pesan tersimpan di SQLite, jadi restart tidak mengirim ulang pesan lama.
- VPS yang belum pernah mengirim heartbeat belum dinilai.
- Pesan yang gagal dikirim diulang berurutan dengan jeda 30 detik yang berlipat dua sampai 30 menit, lalu dibuang setelah 24 jam.
- Kalau semua cek URL gagal bersamaan, cek dulu koneksi watcher sendiri.

### Jam tenang

Mati secara default. Saat aktif, hanya `critical` yang dikirim untuk workspace terpilih. Alert lain tetap tercatat dan dirangkum saat jam tenang selesai, kalau masih aktif. Zona waktu mengikuti konfigurasi, dan rentang boleh melewati tengah malam.
