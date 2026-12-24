# Panduan pasang watcher dengan Caddy

Panduan ini memasang `aveska-watcher` di VPS terpisah, memasang HTTPS lewat Caddy, menghubungkan Telegram, lalu mendaftarkan VPS yang dipantau. Perintah `aveska-watcher install` dan `pair` belum ada, jadi pemasangan dilakukan dengan tangan.

Butuh:

- VPS watcher dengan Ubuntu 22.04 atau 24.04, idealnya beda provider atau lokasi dari VPS yang dipantau.
- Subdomain, misalnya `watcher.example.com`.
- Collector `aveska` sudah terpasang di VPS yang dipantau.

Ganti `watcher.example.com` di semua perintah dengan subdomainmu.

## 1. DNS dan firewall

1. Buat record `A` (dan `AAAA` kalau ada IPv6) untuk subdomain ke IP VPS watcher.
2. Buka port 80 dan 443. Dengan `ufw`: `sudo ufw allow 80,443/tcp`. Port 8080 tidak perlu dibuka, karena watcher hanya mendengar di `127.0.0.1`.

## 2. Caddy

Pasang Caddy dari paket resmi sesuai [panduan pasang Caddy](https://caddyserver.com/docs/install) bagian Debian, Ubuntu, Raspbian. Lalu isi `/etc/caddy/Caddyfile`:

```
watcher.example.com {
    reverse_proxy 127.0.0.1:8080
}
```

Muat ulang dengan `sudo systemctl reload caddy`. Caddy mengambil sertifikat HTTPS sendiri setelah DNS mengarah ke VPS ini.

## 3. Binary

Pakai `amd64` atau `arm64` sesuai VPS (`uname -m`: `x86_64` berarti `amd64`, `aarch64` berarti `arm64`).

```
cd /tmp
ARCH=amd64
curl -fLO https://github.com/fndiamd/aveska-collector/releases/latest/download/aveska-watcher-linux-$ARCH
curl -fLO https://github.com/fndiamd/aveska-collector/releases/latest/download/SHA256SUMS
sha256sum --check --ignore-missing SHA256SUMS
sudo install -o root -g root -m 755 aveska-watcher-linux-$ARCH /usr/local/bin/aveska-watcher
aveska-watcher version
```

Berhenti kalau `sha256sum` tidak menulis `OK`.

## 4. User, pengaturan, dan service

```
sudo useradd --system --home-dir /var/lib/aveska-watcher --shell /usr/sbin/nologin aveska-watcher
sudo install -d -o root -g root -m 755 /etc/aveska-watcher
sudo curl -fLo /etc/aveska-watcher/env https://raw.githubusercontent.com/fndiamd/aveska-collector/main/deploy/watcher.env.example
sudo chmod 600 /etc/aveska-watcher/env
sudo curl -fLo /etc/systemd/system/aveska-watcher.service https://raw.githubusercontent.com/fndiamd/aveska-collector/main/deploy/aveska-watcher.service
```

File env milik `root:root` dengan izin 600. systemd membacanya sebagai root lalu menjalankan watcher sebagai user `aveska-watcher`. Database ada di `/var/lib/aveska-watcher/watcher.db`.

| Nama | Isi | Bawaan |
|---|---|---|
| `LISTEN` | Alamat yang diteruskan Caddy | `127.0.0.1:8080` |
| `TELEGRAM_BOT_TOKEN` | Token bot | kosong |
| `TELEGRAM_CHAT_ID` | Chat tujuan alert | kosong |
| `TIMEZONE` | Zona waktu jam di pesan | `Asia/Jakarta` |
| `DB` | File database | `/var/lib/aveska-watcher/watcher.db` |

## 5. Telegram

1. Buka @BotFather di Telegram, kirim `/newbot`, lalu simpan tokennya.
2. Kirim satu pesan apa saja ke bot barumu.
3. Buka `https://api.telegram.org/bot<TOKEN>/getUpdates` di browser. Angka `chat.id` di jawabannya adalah chat ID. Untuk grup, tambahkan bot ke grup dan kirim pesan di sana; chat ID grup diawali `-`.
4. Isi keduanya di file env dengan `sudo nano /etc/aveska-watcher/env`.

Jalankan:

```
sudo systemctl daemon-reload
sudo systemctl enable --now aveska-watcher
sudo aveska-watcher test-telegram
sudo aveska-watcher doctor
curl https://watcher.example.com/healthz
```

`curl` harus menjawab `ok`. Setelah mengubah file env, jalankan `sudo systemctl restart aveska-watcher`.

## 6. Daftarkan VPS yang dipantau

Di VPS watcher, buat token untuk satu VPS. `id` dipakai watcher; `--name` muncul di pesan alert.

```
sudo aveska-watcher server token db-prod-1 --name db-prod-1
```

Token hanya ditampilkan sekali. Di VPS yang dipantau, jalankan perintah ini lalu tempel token dan tekan Enter. Token dibaca dari stdin supaya tidak tersimpan di riwayat shell.

```
sudo aveska watcher add https://watcher.example.com --token-stdin
```

Collector dijalankan ulang dan mengirim heartbeat tiap 60 detik. Setelah sekitar 2 menit, cek dari kedua sisi:

```
sudo aveska doctor                  di VPS yang dipantau
sudo aveska-watcher server list     di VPS watcher
```

Menjalankan `server token` lagi untuk id yang sama membuat token baru dan langsung mematikan token lama. Setelah itu ulangi `aveska watcher add` dengan token baru.

Kalau rekan juga memantau VPS ini dengan watcher miliknya, admin VPS menjalankan `aveska watcher add` sekali lagi dengan alamat dan token dari watcher rekan. Collector mengirim ke semua watcher secara terpisah.

## 7. Uji alert

Di VPS yang dipantau:

```
sudo systemctl stop aveska
```

Dalam 2 sampai 3,5 menit, Telegram menerima `[KRITIS] VPS db-prod-1 tidak mengirim kabar`. Nyalakan lagi dengan `sudo systemctl start aveska`; dalam 1 menit masuk `[PULIH] VPS db-prod-1 mengirim kabar lagi`.

## Pesan yang dikirim

| Aturan | Kapan | Pesan pulih |
|---|---|---|
| VPS mati | Tidak ada heartbeat 3 menit; diulang tiap 30 menit selama masih mati | Saat heartbeat masuk lagi |
| RAM tinggi | ≥ 90% selama 5 menit | Setelah di bawah 85% |
| Disk tinggi | ≥ 80% | Setelah di bawah 75% |

Setelah watcher menyala, VPS baru dinilai mati 3 menit kemudian, jadi restart watcher tidak membuat alert palsu. Pesan yang gagal terkirim diulang dengan jeda 30 detik sampai 30 menit, paling lama 24 jam.

## Perbarui dan hapus

Perbarui dengan mengulang langkah 3, lalu `sudo systemctl restart aveska-watcher`. Database dan pengaturan tetap.

Hapus satu VPS: `sudo aveska-watcher server remove db-prod-1` di watcher, dan `sudo aveska watcher remove https://watcher.example.com` di VPS yang dipantau.

Hapus watcher seluruhnya:

```
sudo systemctl disable --now aveska-watcher
sudo rm /etc/systemd/system/aveska-watcher.service /usr/local/bin/aveska-watcher
sudo rm -r /etc/aveska-watcher /var/lib/aveska-watcher
sudo userdel aveska-watcher
sudo systemctl daemon-reload
```

Hapus juga blok subdomain dari Caddyfile lalu `sudo systemctl reload caddy`.

## Masalah umum

| Gejala | Periksa |
|---|---|
| `aveska doctor` menulis `HTTP 401` | Token salah atau sudah diganti. Buat token baru dan ulangi `aveska watcher add`. |
| `aveska doctor` menulis `connection refused` atau `timeout` | DNS, port 443, Caddy, dan `aveska-watcher doctor`. |
| `server list` tidak menampilkan heartbeat | `journalctl -u aveska -n 50` di VPS yang dipantau. |
| Tidak ada pesan Telegram | `sudo aveska-watcher doctor` dan `sudo aveska-watcher test-telegram`. |

Pemantauan watcher itu sendiri dikerjakan di Tahap 4.
