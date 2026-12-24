# Aturan proyek aveska-collector

Monitoring VPS dan aplikasi web untuk pemakaian pribadi. Repo ini berisi collector dan watcher (Go). Aplikasi Flutter ada di repo terpisah `aveska` (Windows: `D:\Code\aveska`). Baca `docs/01-arsitektur.md` sebelum mengubah arsitektur dan `docs/06-tahapan.md` untuk tahap yang sedang dikerjakan.

## Batasan produk

- Collector murni monitoring dan read-only. Jangan menambah AI, restart service, atau eksekusi perintah dari jauh.
- Sebut program di VPS sebagai **collector**, bukan agent.
- Tidak ada fitur berbagi, undangan, atau peran anggota. Setiap orang memakai aplikasi, SSH key, dan watcher sendiri.
- Satu VPS boleh dipantau beberapa orang: collector mendukung banyak key dan banyak watcher.
- SSH key adalah mode koneksi utama. Tailscale opsional dan tetap memakai SSH key.
- Jam tenang mati secara default.
- Bukan project manager atau task manager.

## Struktur repo

```
cmd/aveska/          binary collector
cmd/aveska-watcher/  binary watcher
internal/            paket Go bersama
contracts/           contoh JSON, sumber kebenaran bentuk data
docs/                rancangan
```

`contracts/` dan `docs/` di repo ini adalah sumber utama. Setelah mengubahnya, salin juga ke repo `aveska`.

## Cara kerja

- Kerjakan hanya tahap yang diminta. Sampaikan rencana singkat sebelum menulis kode.
- Perubahan bentuk JSON dimulai dari `contracts/` dan `docs/02-kontrak-data.md`, lalu Go, lalu Dart.
- Cek versi stabil dan dokumentasi library sebelum memasangnya. Jangan menebak API.
- Tulis tes bersama kodenya. Jangan melemahkan tes supaya lolos.
- Jangan menjalankan installer di laptop ini. Pakai container atau VPS percobaan.
- Jangan menyentuh konfigurasi SSH atau firewall server tanpa persetujuan eksplisit.
- Kode dan nama variabel dalam bahasa Inggris. Teks aplikasi dalam bahasa Indonesia.
- Pesan commit dan deskripsi PR tidak boleh memuat baris `Co-Authored-By` atau atribusi Claude/AI lainnya.

## Go

- `CGO_ENABLED=0`, target linux/amd64 dan linux/arm64.
- Utamakan standard library. SQLite memakai driver Go murni.
- Semua I/O punya timeout. Kegagalan satu pembaca tidak boleh mematikan collector.
- Waktu disimpan sebagai Unix detik UTC.
- Selesai berarti lolos: `gofmt -l .`, `go vet ./...`, `CGO_ENABLED=1 go test -race ./...` (`-race` butuh CGO dan gcc, khusus saat tes). Ringkasnya `make check`; build rilis `make build`.

## Flutter

Lihat CLAUDE.md di repo `aveska`.

## Keamanan

- Private key hanya di penyimpanan aman HP. Jangan pernah dikirim, dicatat di log, atau disimpan di watcher.
- Tolak koneksi SSH saat host key berubah.
- Jangan commit `.env`, `google-services.json`, `GoogleService-Info.plist`, service account, keystore, IP asli, atau data client.
- Sensor token, email, dan password dari pesan error sebelum disimpan.
