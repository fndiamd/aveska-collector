# aveska-collector

Monitoring VPS dan aplikasi web untuk pemakaian pribadi. Repo ini berisi dua binary Go:

| Binary | Berjalan di | Tugas |
|---|---|---|
| `aveska` (collector) | Setiap VPS yang dipantau | Membaca resource, service, dan log; menjawab query lewat SSH |
| `aveska-watcher` | Satu VPS terpisah milikmu | Menerima heartbeat, mengecek URL, mengirim alert |

Aplikasi Flutter ada di repo [aveska](https://github.com/fndiamd/aveska). Collector murni monitoring, tanpa AI di VPS.

Status: **Tahap 1**. Collector membaca CPU, RAM, disk, jaringan, load, dan service, menyimpannya di SQLite, dan menjawab `snapshot`, `history`, `errors`, serta `version`. Watcher baru mendukung `version`.

Coba lokal tanpa memasang apa pun:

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
```

## Build dan cek

```
make check   # gofmt, go vet, go test -race (butuh gcc)
make build   # dist/<binary>-linux-{amd64,arm64}
```

Tanpa `make`:

```
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o dist/aveska-linux-arm64 ./cmd/aveska
```

Rahasia seperti token bot dan kredensial Firebase tidak pernah masuk repo atau chat.
