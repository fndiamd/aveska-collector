# Panduan pasang watcher dengan Caddy

Panduan ini memasang `aveska-watcher` di VPS terpisah, memasang HTTPS lewat Caddy, menghubungkan Telegram, mendaftarkan VPS yang dipantau, menghubungkan HP, dan memasang pengawas untuk watcher itu sendiri.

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

## 3. Binary dan pemasangan

Pakai `amd64` atau `arm64` sesuai VPS (`uname -m`: `x86_64` berarti `amd64`, `aarch64` berarti `arm64`).

```
cd /tmp
ARCH=amd64
curl -fLO https://github.com/fndiamd/aveska-collector/releases/latest/download/aveska-watcher-linux-$ARCH
curl -fLO https://github.com/fndiamd/aveska-collector/releases/latest/download/SHA256SUMS
sha256sum --check --ignore-missing SHA256SUMS
chmod +x aveska-watcher-linux-$ARCH
sudo ./aveska-watcher-linux-$ARCH install --domain watcher.example.com --dry-run
sudo ./aveska-watcher-linux-$ARCH install --domain watcher.example.com
```

Berhenti kalau `sha256sum` tidak menulis `OK`. `--dry-run` hanya menampilkan rencana. `install` membuat user sistem `aveska-watcher`, menyalin binary ke `/usr/local/bin/aveska-watcher`, menulis `/etc/aveska-watcher/env` dan unit systemd, lalu menyalakan service. Menjalankannya lagi aman: file env yang sudah ada tidak diubah kecuali `PUBLIC_URL`.

## 4. Pengaturan

File env milik `root:root` dengan izin 600. systemd membacanya sebagai root lalu menjalankan watcher sebagai user `aveska-watcher`. Database ada di `/var/lib/aveska-watcher/watcher.db`.

| Nama | Isi | Bawaan |
|---|---|---|
| `LISTEN` | Alamat yang diteruskan Caddy | `127.0.0.1:8080` |
| `PUBLIC_URL` | Alamat https watcher, diisi `install` | kosong |
| `TELEGRAM_BOT_TOKEN` | Token bot | kosong |
| `TELEGRAM_CHAT_ID` | Chat tujuan alert | kosong |
| `TIMEZONE` | Zona waktu sampai aplikasi menyimpan konfigurasi | `Asia/Jakarta` |
| `HEALTHCHECK_URL` | URL ping pengawas watcher, lihat langkah 9 | kosong |
| `NET_CHECK` | Alamat untuk memastikan watcher sendiri online; `off` mematikan | `1.1.1.1:443,8.8.8.8:443` |
| `DB` | File database | `/var/lib/aveska-watcher/watcher.db` |

## 5. Telegram

1. Buka @BotFather di Telegram, kirim `/newbot`, lalu simpan tokennya.
2. Kirim satu pesan apa saja ke bot barumu.
3. Buka `https://api.telegram.org/bot<TOKEN>/getUpdates` di browser. Angka `chat.id` di jawabannya adalah chat ID. Untuk grup, tambahkan bot ke grup dan kirim pesan di sana; chat ID grup diawali `-`.
4. Isi keduanya di file env dengan `sudo nano /etc/aveska-watcher/env`.

Jalankan:

```
sudo systemctl restart aveska-watcher
sudo aveska-watcher test-telegram
sudo aveska-watcher doctor
curl https://watcher.example.com/healthz
```

`curl` harus menjawab `ok`. Setelah mengubah file env, jalankan `sudo systemctl restart aveska-watcher`.

## 6. Daftarkan VPS yang dipantau

Kalau aplikasi sudah terhubung ke watcher (langkah 7), token VPS dibuat dari aplikasi: buka detail VPS, pilih **Hubungkan ke watcher**, lalu salin perintah yang muncul. Tanpa aplikasi, buat di VPS watcher untuk satu VPS. `id` dipakai watcher; `--name` muncul di pesan alert.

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

## 7. Hubungkan HP

```
sudo aveska-watcher pair
```

Perintah ini menampilkan kode 6 angka yang berlaku 10 menit dan sekali pakai. Di aplikasi, buka **Setelan → Pasang watcher**, isi alamat watcher dan kode itu. Setelah 5 kode salah, buat kode baru. Lihat HP yang terhubung dengan `sudo aveska-watcher devices`, dan cabut HP yang hilang dengan `sudo aveska-watcher revoke d1`; tokennya langsung ditolak.

Setelah terhubung, aplikasi menyimpan konfigurasi ke watcher. Kalau watcher sudah punya konfigurasi dari HP lain atau dari HP lama, aplikasi menawarkan untuk memakainya. Push ke HP butuh langkah Firebase di `09-panduan-firebase.md`; tanpa itu alert tetap masuk Telegram.

## 8. Uji alert

Di VPS yang dipantau:

```
sudo systemctl stop aveska
```

Dalam 2 sampai 3,5 menit, Telegram menerima `[KRITIS] VPS db-prod-1 tidak mengirim kabar`. Nyalakan lagi dengan `sudo systemctl start aveska`; dalam 1 menit masuk `[PULIH] VPS db-prod-1 mengirim kabar lagi`.

## 9. Awasi watcher

Watcher yang mati tidak bisa memberi tahu dirinya sendiri. Cara termudah:

1. Buat akun gratis di Healthchecks.io, lalu buat check dengan period 1 menit dan grace 5 menit.
2. Salin URL ping-nya, misalnya `https://hc-ping.com/<uuid>`.
3. Isi `HEALTHCHECK_URL=` di `/etc/aveska-watcher/env`, lalu `sudo systemctl restart aveska-watcher`.
4. Atur notifikasi Healthchecks.io ke email atau Telegram.

Watcher hanya mengirim ping selama sehat, jadi watcher yang mati, macet, atau kehilangan jaringan membuat ping berhenti. Kalau rekan juga punya watcher, kalian bisa saling menambahkan `https://<watcher-lain>/healthz` sebagai app di aplikasi.

## Pesan yang dikirim

| Aturan | Kapan | Pesan pulih |
|---|---|---|
| VPS mati | Tidak ada heartbeat 3 menit; diulang tiap 30 menit selama masih mati | Saat heartbeat masuk lagi |
| App mati | 3 cek URL gagal berturut-turut; diulang tiap 30 menit | Saat cek berhasil lagi |
| RAM tinggi | ≥ batas (bawaan 90%) selama 5 menit | Setelah 5 poin di bawah batas |
| Disk tinggi | ≥ batas (bawaan 80%) | Setelah 5 poin di bawah batas |
| Service berhenti | Tidak aktif di 2 sampel berturut-turut | Saat aktif lagi |
| SSL hampir habis | Sertifikat berlaku kurang dari 14 hari | Saat sertifikat diperbarui |

App di VPS yang mati digabung ke pesan VPS. Jam tenang mati secara default; kalau diaktifkan dari aplikasi, hanya pesan `[KRITIS]` yang lolos dan sisanya dirangkum saat jam tenang selesai.

Setelah watcher menyala, VPS baru dinilai mati 3 menit kemudian, jadi restart watcher tidak membuat alert palsu. Pesan yang gagal terkirim diulang dengan jeda 30 detik sampai 30 menit, paling lama 24 jam.

## Perbarui, cadangkan, dan hapus

Perbarui dengan mengulang langkah 3. `install` mengganti binary dan menjalankan ulang service; database dan pengaturan tetap.

Cadangkan database dengan `sudo aveska-watcher backup /root/watcher-$(date +%F).db`. Salinan berisi konfigurasi, daftar HP, dan hash token, tetapi tidak berisi token Telegram di file env.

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
| Tidak ada pesan Telegram | `sudo aveska-watcher doctor` dan `sudo aveska-watcher test-telegram`. Kalau Telegram dijadikan cadangan di aplikasi, pesan hanya masuk saat push tidak sampai. |
| Push tidak masuk | Baris push di `sudo aveska-watcher doctor`, lalu **Kirim notifikasi uji** di aplikasi. Lihat `09-panduan-firebase.md`. |
| `/healthz` menjawab 503 | Lihat alasannya di jawaban dan `journalctl -u aveska-watcher -n 50`. |
| `doctor` menulis watcher tidak bisa membuka koneksi ke `NET_CHECK` | Firewall keluar memblokir alamat itu. Isi `NET_CHECK` dengan alamat lain yang bisa dijangkau, atau `off`. |
