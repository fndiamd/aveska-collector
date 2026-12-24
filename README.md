# aveska-collector

Monitoring VPS dan aplikasi web untuk pemakaian pribadi. Repo ini berisi dua binary Go:

| Binary | Berjalan di | Tugas |
|---|---|---|
| `aveska` (collector) | Setiap VPS yang dipantau | Membaca resource, service, dan log; menjawab query lewat SSH |
| `aveska-watcher` | Satu VPS terpisah milikmu | Menerima heartbeat, mengecek URL, mengirim alert |

Aplikasi Flutter ada di repo [aveska](https://github.com/fndiamd/aveska). Collector murni monitoring, tanpa AI di VPS.

Status: **Tahap 2**. Collector membaca CPU, RAM, disk, jaringan, load, dan service, menyimpannya di SQLite, dan menjawab `snapshot`, `history`, `errors`, serta `version` lewat SSH. Pemasangan, key, `doctor`, dan unit systemd sudah ada. Watcher baru mendukung `version`.

## Pasang di VPS

Butuh Linux dengan systemd (diuji di Ubuntu 24.04), amd64 atau arm64. Buat key di HP atau laptop dulu, lalu di VPS:

```
VER=0.2.0                       # lihat https://github.com/fndiamd/aveska-collector/releases
ARCH=$(dpkg --print-architecture)   # amd64 atau arm64
curl -fLO https://github.com/fndiamd/aveska-collector/releases/download/v$VER/aveska-linux-$ARCH
curl -fLO https://github.com/fndiamd/aveska-collector/releases/download/v$VER/SHA256SUMS
sha256sum --check --ignore-missing SHA256SUMS
chmod +x aveska-linux-$ARCH
sudo ./aveska-linux-$ARCH install --key "ssh-ed25519 AAAA... hp-saya" --dry-run   # lihat rencananya
sudo ./aveska-linux-$ARCH install --key "ssh-ed25519 AAAA... hp-saya"
sudo aveska doctor
```

Installer menawarkan service yang ditemukan (nginx, php-fpm, mysql, dan lainnya) untuk dipilih. Bisa juga langsung dengan `--services nginx,mysql`. Installer tidak mengubah `sshd_config` atau firewall. Kalau ada `AllowUsers` atau aturan lain yang menghalangi user `aveska`, installer hanya memberi tahu.

Key HP hanya bisa menjalankan `query`, karena baris `authorized_keys`-nya memakai `restrict,command="/usr/local/bin/aveska query"`. Shell, SFTP, PTY, dan port forwarding ditolak. Tes dari laptop:

```
ssh -i ~/.ssh/hp-saya aveska@IP-VPS snapshot
```

| Perintah | Guna |
|---|---|
| `sudo aveska install [--key ...] [--services a,b] [--dry-run]` | Pasang, atau perbarui binary dan unit. Aman diulang, key dan data tetap |
| `sudo aveska key add "ssh-ed25519 ..."` | Tambah key HP lain |
| `aveska key list` | Daftar key dan fingerprint |
| `sudo aveska key remove SHA256:...` | Cabut key |
| `sudo aveska doctor` | Cek izin, key, service, sampel terakhir, serta RAM dan CPU collector |
| `sudo aveska uninstall [--purge]` | Hapus collector. Tanpa `--purge`, key, konfigurasi, dan data disimpan |

Semua perintah yang mengubah sistem mendukung `--dry-run`.

## Coba lokal

Tanpa memasang apa pun:

```
go run ./cmd/aveska serve --db /tmp/aveska.db --config /tmp/aveska-config.json --interval 5s
SSH_ORIGINAL_COMMAND=snapshot go run ./cmd/aveska query --db /tmp/aveska.db
go run ./cmd/aveska query --db /tmp/aveska.db history cpu 1h
```

## Isi folder

```
CLAUDE.md                aturan proyek, dibaca otomatis oleh Claude Code
cmd/aveska/              binary collector
cmd/aveska-watcher/      binary watcher
internal/                paket Go bersama
contracts/               contoh JSON, sumber kebenaran bentuk data dan data tes
docs/                    rancangan, tahapan 0-10
test/integration/        tes pemasangan di container Ubuntu 24.04 bersystemd dan sshd
```

## Build dan cek

```
make check   # gofmt, go vet, go test -race (butuh gcc)
make build   # dist/<binary>-linux-{amd64,arm64}
test/integration/run.sh   # butuh docker; dijalankan CI, jangan pasang di laptop
```

Rilis: push tag `vX.Y.Z`. Workflow `release` membangun keempat binary dan `SHA256SUMS`, lalu membuat GitHub Release.

Tanpa `make`:

```
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o dist/aveska-linux-arm64 ./cmd/aveska
```

Rahasia seperti token bot dan kredensial Firebase tidak pernah masuk repo atau chat.
