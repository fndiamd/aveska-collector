# aveska-collector

Monitoring VPS dan aplikasi web untuk pemakaian pribadi. Repo ini berisi dua binary Go:

| Binary | Berjalan di | Tugas |
|---|---|---|
| `aveska` (collector) | Setiap VPS yang dipantau | Membaca resource, service, dan log; menjawab query lewat SSH |
| `aveska-watcher` | Satu VPS terpisah milikmu | Menerima heartbeat, mengecek URL, mengirim alert |

Aplikasi Flutter ada di repo [aveska](https://github.com/fndiamd/aveska). Collector murni monitoring, tanpa AI di VPS.

Status: **Tahap 10**, rilis v0.3.0 untuk uji lapangan. Collector membaca resource, service, log SSH, OOM, nginx, serta error app Laravel dan WordPress, lalu menjawab HP lewat SSH dan mengirim heartbeat ke watcher. Watcher mengecek URL, menilai aturan, dan mengirim alert lewat Telegram dan push FCM.

## Pasang

- Collector di VPS yang dipantau: [docs/11-panduan-collector.md](docs/11-panduan-collector.md), termasuk cara memperbarui dan menghapus.
- Watcher di VPS terpisah: [docs/07-panduan-watcher.md](docs/07-panduan-watcher.md).
- Push ke HP: [docs/09-panduan-firebase.md](docs/09-panduan-firebase.md).

Key HP hanya bisa menjalankan `aveska query`. Shell, SFTP, PTY, dan port forwarding ditolak. Installer tidak mengubah `sshd_config` atau firewall. Semua perintah yang mengubah sistem mendukung `--dry-run`. Tinjauan keamanan ada di [docs/10-tinjauan-keamanan.md](docs/10-tinjauan-keamanan.md).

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
docs/                    rancangan, tahapan 0-10, panduan pasang dan rilis
test/integration/        tes pemasangan di container Ubuntu 24.04 bersystemd dan sshd
```

## Build dan cek

```
make check   # gofmt, go vet, go test -race (butuh gcc)
make build   # dist/<binary>-linux-{amd64,arm64}
test/integration/run.sh       # butuh docker; dijalankan CI, jangan pasang di laptop
test/integration/upgrade.sh   # pembaruan dari rilis lama mempertahankan data
```

Rilis: push tag `vX.Y.Z`. Workflow `release` membangun keempat binary dan `SHA256SUMS`, lalu membuat GitHub Release. Langkah lengkap, termasuk APK, ada di [docs/12-rilis-apk.md](docs/12-rilis-apk.md).

Tanpa `make`:

```
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o dist/aveska-linux-arm64 ./cmd/aveska
```

Rahasia seperti token bot dan kredensial Firebase tidak pernah masuk repo atau chat.
