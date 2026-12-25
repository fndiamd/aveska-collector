# Panduan pasang, perbarui, dan hapus collector

Panduan ini untuk siapa saja yang ingin memantau VPS-nya sendiri dengan aplikasi Aveska. Kamu butuh akses `sudo` di VPS, aplikasi Aveska di HP, dan sekitar 10 menit. Watcher (alert saat VPS mati) dipasang terpisah, lihat `07-panduan-watcher.md`. Collector tetap berguna tanpa watcher: data dibaca langsung oleh HP lewat SSH.

Collector hanya membaca. Ia tidak menjalankan perintah dari HP, tidak me-restart service, dan tidak mengubah `sshd_config` atau firewall.

Butuh:

- Linux dengan systemd, amd64 atau arm64. Diuji di Ubuntu 22.04 dan 24.04.
- Port SSH VPS bisa dijangkau dari HP, lewat IP publik atau Tailscale.
- Aplikasi Aveska terpasang di HP.

## 1. Buat key di HP

Di aplikasi: Setelan → SSH key → Buat key khusus HP ini. Salin public key yang tampil: satu baris berawalan `ssh-ed25519`. Private key tetap di penyimpanan aman HP dan tidak pernah keluar.

Wizard Tambah VPS di aplikasi juga menampilkan perintah langkah 2 lengkap dengan key-mu.

## 2. Pasang di VPS

Login ke VPS seperti biasa, lalu:

```
cd /tmp
VER=0.3.0                             # rilis terbaru: https://github.com/fndiamd/aveska-collector/releases
ARCH=$(dpkg --print-architecture)     # amd64 atau arm64
curl -fLO https://github.com/fndiamd/aveska-collector/releases/download/v$VER/aveska-linux-$ARCH
curl -fLO https://github.com/fndiamd/aveska-collector/releases/download/v$VER/SHA256SUMS
sha256sum --check --ignore-missing SHA256SUMS
chmod +x aveska-linux-$ARCH
sudo ./aveska-linux-$ARCH install --key "ssh-ed25519 AAAA... hp-saya" --dry-run
sudo ./aveska-linux-$ARCH install --key "ssh-ed25519 AAAA... hp-saya"
```

Di distro tanpa `dpkg`, pakai `uname -m`: `x86_64` berarti `amd64`, `aarch64` berarti `arm64`.

- Berhenti kalau `sha256sum` tidak menulis `OK`.
- `--dry-run` hanya menampilkan rencana. Tidak ada yang diubah.
- `install` menawarkan service yang ditemukan (nginx, php-fpm, mysql, dan lainnya). Bisa juga langsung `--services nginx,mysql`.
- `install` membuat user sistem `aveska` tanpa password, menyalin binary ke `/usr/local/bin/aveska`, menulis key ke `/opt/aveska/.ssh/authorized_keys`, lalu menyalakan service `aveska`.

Key HP hanya bisa menjalankan `aveska query`. Shell, SFTP, PTY, dan port forwarding ditolak.

## 3. Periksa

```
sudo aveska doctor
```

Semua baris harus `OK`. Baris `PERINGATAN` menyebut cara memperbaikinya, misalnya `AllowUsers` di `sshd_config` yang belum memuat `aveska`. Ubah konfigurasi SSH sendiri hanya kalau kamu paham akibatnya, dan siapkan konsol darurat provider.

Data pertama tersedia sekitar 1 menit setelah pemasangan.

## 4. Tambahkan VPS di aplikasi

Di aplikasi: Tambah VPS. Isi IP atau nama host, port SSH, dan user `aveska`. Saat pertama terhubung, aplikasi menampilkan sidik jari host beserta perintah `ssh-keygen -lf ...` untuk mengeceknya. Jalankan perintah itu di VPS dan setujui hanya kalau hasilnya sama. Kalau suatu saat sidik jari berubah tanpa kamu memasang ulang server, aplikasi menolak terhubung. Itu disengaja.

## 5. Opsional

| Keperluan | Perintah |
|---|---|
| Tambah HP lain (milikmu atau rekan, masing-masing key sendiri) | `sudo aveska key add "ssh-ed25519 ..."` |
| Lihat key terdaftar | `aveska key list` |
| Cabut key | `sudo aveska key remove SHA256:...` |
| Pantau error app Laravel atau WordPress | `sudo aveska app add <nama> --path <folder> --type laravel\|wordpress`, lalu jalankan perintah `setfacl` yang disarankan `doctor` bila ada |
| Kirim heartbeat ke watcher | `sudo aveska watcher add https://watcher.example.com --token-stdin` (token dari `sudo aveska-watcher server token`) |

Satu VPS boleh dipantau beberapa orang. Setiap orang memakai key dan watcher sendiri.

## Perbarui

Ulangi langkah 2 dengan versi baru, tanpa `--key`:

```
cd /tmp
VER=<versi-baru>
ARCH=$(dpkg --print-architecture)
curl -fLO https://github.com/fndiamd/aveska-collector/releases/download/v$VER/aveska-linux-$ARCH
curl -fLO https://github.com/fndiamd/aveska-collector/releases/download/v$VER/SHA256SUMS
sha256sum --check --ignore-missing SHA256SUMS
chmod +x aveska-linux-$ARCH
sudo ./aveska-linux-$ARCH install --dry-run
sudo ./aveska-linux-$ARCH install
sudo aveska doctor
```

`install` mengganti binary dan unit systemd, lalu me-restart service. Key, daftar service, app, watcher, dan riwayat data tetap. Database diperbarui otomatis saat collector baru pertama jalan. Tes `test/integration/upgrade.sh` di CI membuktikan ini untuk setiap perubahan: memasang rilis lama, mengisi data, lalu memperbarui.

Menurunkan versi tidak didukung: collector lama menolak database yang sudah diperbarui versi baru (`journalctl -u aveska` menyebut "database schema ... is newer").

## Hapus

```
sudo aveska uninstall --dry-run
sudo aveska uninstall
```

Tanpa `--purge`, service, binary, dan user dihapus, tetapi key, konfigurasi, dan data di `/opt/aveska`, `/etc/aveska`, dan `/var/lib/aveska` disimpan. Pasang lagi kapan saja dan semuanya kembali.

Hapus semuanya:

```
sudo aveska uninstall --purge
```

Lalu hapus VPS itu dari aplikasi. Kalau VPS terdaftar di watcher, jalankan juga `sudo aveska-watcher server remove <id>` di VPS watcher. Menghapus VPS dari aplikasi tidak menyentuh collector di server.

## Masalah umum

| Gejala | Periksa |
|---|---|
| Aplikasi: "Key belum terdaftar" | Apakah `aveska key list` memuat fingerprint yang tampil di Setelan → SSH key? Kalau tidak, jalankan `sudo aveska key add` lagi. |
| Aplikasi: "Tidak menjawab" | Port SSH terbuka untuk jaringan HP? Firewall provider dan `ufw` sama-sama perlu mengizinkannya. |
| Aplikasi: "Identitas server berubah" | Kalau server tidak dipasang ulang, jangan disetujui: bisa jadi ada yang menyadap. Kalau memang dipasang ulang, hapus VPS di aplikasi lalu tambahkan lagi. |
| `doctor`: user `aveska` dihalangi `AllowUsers` atau `AllowGroups` | Tambahkan `aveska` sendiri ke `sshd_config`, cek dengan `sudo sshd -t`, lalu `sudo systemctl reload ssh`. |
| `doctor`: file log berupa symlink | Collector tidak mengikuti symlink di folder log. Arahkan `--php-log` atau konfigurasi app ke file aslinya. |
| Data berhenti | `systemctl status aveska` dan `journalctl -u aveska -n 50`. |
