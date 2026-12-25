# aveska-collector

Monitoring VPS dan aplikasi web untuk pemakaian pribadi. Repo ini berisi dua binary Go. Aplikasi Android ada di repo [aveska](https://github.com/fndiamd/aveska).

| Bagian | Berjalan di | Tugas |
|---|---|---|
| `aveska` (collector) | Setiap VPS yang dipantau | Membaca resource, service, log SSH, OOM, nginx, dan error app Laravel atau WordPress. Menjawab HP lewat SSH dan mengirim heartbeat ke watcher |
| `aveska-watcher` | Satu VPS terpisah milikmu | Menerima heartbeat, mengecek URL app, menilai aturan, lalu mengirim alert ke Telegram dan push HP |
| Aplikasi Aveska | HP Android | Membaca collector langsung lewat SSH, mengatur watcher, menerima push |

```
HP ──SSH (key HP, hanya "aveska query")──▶ VPS: aveska ──heartbeat https──▶ VPS lain: aveska-watcher
 ▲                                                                              │
 └──────────────── https (token HP) ◀─────────────────────────────────── Telegram / push FCM
```

Collector murni monitoring dan read-only: tidak ada perintah jarak jauh, restart service, atau AI. Watcher opsional. Tanpa watcher, aplikasi tetap menampilkan data lewat SSH, tetapi tidak ada alert saat VPS mati.

Status: **v0.3.0**, Tahap 10 (uji lapangan). Lihat [docs/06-tahapan.md](docs/06-tahapan.md).

## Mulai dari nol

Urutan untuk pemakaian pertama. Setiap langkah menunjuk panduan lengkapnya.

### 1. Siapkan

| Butuh | Untuk | Wajib |
|---|---|---|
| HP Android yang bisa memasang APK dari luar Play Store | Aplikasi | Ya |
| VPS Linux dengan systemd (Ubuntu 22.04 atau 24.04) dan akses `sudo` | Collector | Ya |
| VPS kedua, idealnya beda provider atau lokasi | Watcher | Untuk alert |
| Subdomain dengan record `A` ke VPS kedua, misalnya `watcher.example.com` | HTTPS watcher | Untuk alert |
| Bot Telegram dari @BotFather dan chat ID | Alert Telegram | Untuk alert |
| Proyek Firebase | Push ke HP | Tidak, Telegram cukup |
| Akun Healthchecks.io gratis | Mengawasi watcher itu sendiri | Tidak |

### 2. Pasang aplikasi di HP

Bangun APK dari repo [aveska](https://github.com/fndiamd/aveska) (lihat README di sana), atau minta APK rilis dari pemilik proyek. Di aplikasi, buka Setelan → SSH key → Buat key khusus HP ini, lalu salin public key-nya.

### 3. Pasang collector di setiap VPS

```
cd /tmp
VER=0.3.0
ARCH=$(dpkg --print-architecture)     # amd64 atau arm64
curl -fLO https://github.com/fndiamd/aveska-collector/releases/download/v$VER/aveska-linux-$ARCH
curl -fLO https://github.com/fndiamd/aveska-collector/releases/download/v$VER/SHA256SUMS
sha256sum --check --ignore-missing SHA256SUMS
chmod +x aveska-linux-$ARCH
sudo ./aveska-linux-$ARCH install --key "ssh-ed25519 AAAA... hp-saya" --dry-run
sudo ./aveska-linux-$ARCH install --key "ssh-ed25519 AAAA... hp-saya"
sudo aveska doctor
```

Lalu di aplikasi: Tambah VPS, isi alamat, port SSH, dan user `aveska`, lalu cocokkan sidik jari host. Data tampil sekitar 1 menit setelah pemasangan.

Panduan lengkap, termasuk memantau app Laravel atau WordPress, memperbarui, dan menghapus: [docs/11-panduan-collector.md](docs/11-panduan-collector.md).

### 4. Pasang watcher di VPS kedua

Ringkasan [docs/07-panduan-watcher.md](docs/07-panduan-watcher.md):

1. Arahkan DNS subdomain ke VPS watcher, buka port 80 dan 443.
2. Pasang Caddy dengan `reverse_proxy 127.0.0.1:8080` untuk subdomain itu. HTTPS diurus Caddy.
3. Unduh `aveska-watcher-linux-$ARCH` dan `SHA256SUMS` dari rilis yang sama, cek dengan `sha256sum`, lalu:

   ```
   sudo ./aveska-watcher-linux-$ARCH install --domain watcher.example.com
   ```

4. Isi `TELEGRAM_BOT_TOKEN` dan `TELEGRAM_CHAT_ID` di `/etc/aveska-watcher/env`, lalu:

   ```
   sudo systemctl restart aveska-watcher
   sudo aveska-watcher test-telegram
   sudo aveska-watcher doctor
   curl https://watcher.example.com/healthz      # harus "ok"
   ```

### 5. Hubungkan semuanya

| Langkah | Di mana | Perintah |
|---|---|---|
| Hubungkan HP ke watcher | VPS watcher, lalu aplikasi → Setelan → Pasang watcher | `sudo aveska-watcher pair` (kode 6 angka, 10 menit) |
| Buat token VPS | Aplikasi → detail VPS → Hubungkan ke watcher, atau di VPS watcher | `sudo aveska-watcher server token <id> --name <nama>` |
| Kirim heartbeat | VPS yang dipantau, lalu tempel token | `sudo aveska watcher add https://watcher.example.com --token-stdin` |
| Uji alert | VPS yang dipantau | `sudo systemctl stop aveska`, tunggu `[KRITIS]` di Telegram, lalu `sudo systemctl start aveska` |

### 6. Opsional

- Push ke HP: [docs/09-panduan-firebase.md](docs/09-panduan-firebase.md). Butuh APK yang dibangun dengan Firebase dan file service account di `/etc/aveska-watcher/fcm.json`.
- Mengawasi watcher dengan Healthchecks.io: langkah 9 di [docs/07-panduan-watcher.md](docs/07-panduan-watcher.md).

## Perintah

Collector (di VPS yang dipantau):

| Perintah | Guna |
|---|---|
| `sudo aveska install [--key ...] [--services a,b] [--dry-run]` | Pasang, atau perbarui binary dan unit. Aman diulang; key dan data tetap |
| `sudo aveska key add "ssh-ed25519 ..."`, `aveska key list`, `sudo aveska key remove SHA256:...` | Kelola key HP |
| `sudo aveska app add <nama> --path <folder> --type laravel\|wordpress`, `aveska app list`, `sudo aveska app remove <nama>` | Pantau error app |
| `sudo aveska watcher add <url> --token-stdin`, `sudo aveska watcher list`, `sudo aveska watcher remove <url>` | Kelola watcher tujuan heartbeat |
| `sudo aveska doctor` | Cek izin, key, service, pembaca log, watcher, serta RAM dan CPU collector |
| `sudo aveska uninstall [--purge]` | Hapus. Tanpa `--purge`, key, konfigurasi, dan data disimpan |

Watcher (di VPS watcher):

| Perintah | Guna |
|---|---|
| `sudo aveska-watcher install --domain <domain> [--dry-run]` | Pasang atau perbarui. File env yang ada tetap |
| `sudo aveska-watcher server token <id> [--name NAMA]`, `server list`, `server remove <id>` | Kelola VPS yang dipantau |
| `sudo aveska-watcher pair`, `devices`, `revoke <id>` | Kelola HP |
| `sudo aveska-watcher test-telegram` | Kirim pesan uji |
| `sudo aveska-watcher backup <file>` | Salin database |
| `sudo aveska-watcher doctor` | Cek pengaturan, Telegram, push, dan database |

Semua perintah yang mengubah sistem mendukung `--dry-run`. Installer tidak mengubah `sshd_config` atau firewall. Key HP hanya bisa menjalankan `aveska query`; shell, SFTP, PTY, dan port forwarding ditolak. Tinjauan keamanan: [docs/10-tinjauan-keamanan.md](docs/10-tinjauan-keamanan.md).

## Memperbarui

Unduh rilis baru, lalu ulangi `install`: tanpa `--key` untuk collector, dengan `--domain` yang sama untuk watcher. Binary dan unit diganti dan service di-restart. Data serta pengaturan tetap. Detail ada di bagian Perbarui pada [docs/11-panduan-collector.md](docs/11-panduan-collector.md) dan [docs/07-panduan-watcher.md](docs/07-panduan-watcher.md).

## Pengembangan

Butuh Go 1.27.5 (lihat `go.mod`). Tidak ada dependensi C: SQLite memakai driver Go murni, dan binary dibangun dengan `CGO_ENABLED=0`.

```
git clone https://github.com/fndiamd/aveska-collector.git
cd aveska-collector
go test ./...
make build                      # dist/<binary>-linux-{amd64,arm64}
```

Tanpa `make`:

```
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o dist/aveska-linux-amd64 ./cmd/aveska
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o dist/aveska-watcher-linux-amd64 ./cmd/aveska-watcher
```

### Coba lokal tanpa memasang apa pun

```
go run ./cmd/aveska serve --db /tmp/aveska.db --config /tmp/aveska-config.json --interval 5s
SSH_ORIGINAL_COMMAND=snapshot go run ./cmd/aveska query --db /tmp/aveska.db
go run ./cmd/aveska query --db /tmp/aveska.db history cpu 1h
```

Jangan menjalankan `install` di laptop. Pakai container atau VPS percobaan.

### Cek sebelum commit

```
gofmt -l .                      # harus kosong
go vet ./...
go test -race ./...             # -race butuh gcc; CI selalu menjalankannya
```

Tes integrasi memakai docker dan berjalan di GitHub Actions, untuk PR dan push ke `main`:

| Skrip | Membuktikan |
|---|---|
| `test/integration/run.sh` | `install`, query lewat SSH, pembatasan key, pembaca log, dan `uninstall` di Ubuntu 24.04 bersystemd |
| `test/integration/upgrade.sh` | Pembaruan dari rilis lama mempertahankan key, konfigurasi, riwayat, dan token watcher |
| `test/integration/watcher.sh` | Heartbeat, alert ke Telegram tiruan, dan dua watcher sekaligus (sekitar 15 menit) |

Perubahan bentuk JSON dimulai dari `contracts/` dan `docs/02-kontrak-data.md`, lalu Go, lalu Dart di repo aplikasi.

## Rilis

```
git tag -a v0.3.1 -m "v0.3.1"
git push origin v0.3.1
```

Workflow `release` menjalankan cek, membangun keempat binary, menulis `SHA256SUMS`, lalu membuat GitHub Release. Setelah itu ganti nilai bawaan `OLD` di `test/integration/upgrade.sh` ke tag baru. Langkah lengkap, termasuk APK bertanda tangan: [docs/12-rilis-apk.md](docs/12-rilis-apk.md).

## Isi folder

```
cmd/aveska/              binary collector
cmd/aveska-watcher/      binary watcher
internal/                paket Go bersama
contracts/               contoh JSON, sumber kebenaran bentuk data dan data tes
deploy/                  unit systemd dan contoh env watcher, sama dengan yang ditulis install
docs/                    rancangan, tahapan 0-10, panduan pasang dan rilis
test/integration/        tes di container Ubuntu 24.04 bersystemd dan sshd
```

| Dokumen | Isi |
|---|---|
| [01-arsitektur](docs/01-arsitektur.md) | Arsitektur dan keputusan desain |
| [02-kontrak-data](docs/02-kontrak-data.md) | Bentuk JSON dan API watcher |
| [03-collector](docs/03-collector.md), [04-watcher](docs/04-watcher.md), [05-mobile-app](docs/05-mobile-app.md) | Rancangan tiap bagian |
| [07-panduan-watcher](docs/07-panduan-watcher.md) | Pasang watcher dengan Caddy dan Telegram |
| [08-tugas-pemilik](docs/08-tugas-pemilik.md) | Uji manual dan daftar uji lapangan |
| [09-panduan-firebase](docs/09-panduan-firebase.md) | Push FCM |
| [10-tinjauan-keamanan](docs/10-tinjauan-keamanan.md) | Tinjauan input dan rahasia |
| [11-panduan-collector](docs/11-panduan-collector.md) | Pasang, perbarui, dan hapus collector |
| [12-rilis-apk](docs/12-rilis-apk.md) | Tag rilis, keystore, APK |

Rahasia seperti token bot, kredensial Firebase, dan keystore tidak pernah masuk repo atau chat.
