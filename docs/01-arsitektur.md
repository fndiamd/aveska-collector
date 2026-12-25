# Arsitektur

## Alur data

```
VPS yang dipantau                    VPS watcher milikmu
┌─────────────────────┐  heartbeat   ┌────────────────────┐
│ aveska serve     │ ───HTTPS───> │ aveska-watcher  │──> cek URL aplikasi
│   /proc, log, D-Bus │  tiap 60 dtk │   aturan + SQLite  │
│   SQLite            │              └─────┬──────────┬───┘
│ aveska query     │                    │          │
└─────────▲───────────┘             Telegram / FCM   HTTPS
          │ SSH key                        │          │
          │ (IP publik atau Tailscale)     ▼          ▼
          └──────────────────────────── Aplikasi Flutter
```

1. Collector mengambil sampel tiap 60 detik dan menyimpannya di SQLite lokal.
2. Aplikasi mengambil detail **langsung dari VPS lewat SSH** saat sedang dibuka.
3. Collector mengirim heartbeat ringkas ke watcher.
4. Watcher mengecek URL, menilai aturan, lalu mengirim alert.
5. Aplikasi mengambil uptime, daftar alert, dan status VPS yang tidak terjangkau dari watcher.

Tanpa watcher, aplikasi tetap menampilkan resource. Alert hanya dinilai saat aplikasi terbuka, uptime tidak punya riwayat, dan aplikasi mengecek URL langsung dari HP.

## Keputusan

| Keputusan | Alasan |
|---|---|
| Data detail lewat SSH, bukan API publik | Tidak ada port tambahan dan jalan di hampir semua VPS |
| Setiap orang punya watcher sendiri | Sesuai pemakaian pribadi, tanpa sistem akun atau peran |
| Ambang batas dinilai di watcher | Dua orang bisa memakai batas berbeda untuk VPS yang sama |
| Collector mendukung banyak watcher | Kamu dan rekan bisa memantau VPS yang sama |
| Telegram dulu, FCM kemudian | Alert bisa diuji sebelum aplikasi selesai; Telegram tetap ada sebagai cadangan push |
| Android dulu | Tidak butuh akun Apple Developer; kode tetap dijaga agar siap iOS |
| Satu repo publik untuk semuanya | Binary mudah diunduh tanpa token; rahasia tetap di luar repo |
| Dua binary terpisah | VPS client tidak memuat kode watcher |

## Dua orang memantau VPS yang sama

1. Orang pertama memasang collector.
2. Orang kedua membuat key di HP-nya, lalu admin server menjalankan `sudo aveska key add "..."`.
3. Kalau orang kedua punya watcher, admin juga menjalankan `sudo aveska watcher add`.

Tidak ada data yang mengalir antar aplikasi. Kalau servernya berbeda, orang kedua memasang collector sendiri.

## Keamanan

### SSH

Key HP dibatasi dengan forced command. Pemegangnya tidak mendapat shell, port forwarding, atau PTY:

```
restrict,command="/usr/local/bin/aveska query" ssh-ed25519 AAAA... hp-fandi
```

`aveska query` membaca `SSH_ORIGINAL_COMMAND`, mencocokkannya dengan daftar perintah tetap, dan menolak yang lain. Isi variabel itu tidak pernah diteruskan ke shell.

### User `aveska`

- Home `/opt/aveska`, `.ssh`, dan `authorized_keys` milik `root:root` dan tidak bisa ditulis user `aveska`. Izinnya 755, 755, dan 644, karena sshd membaca file itu sebagai user tujuan.
- Shell `/bin/sh`, karena forced command dijalankan lewat shell. Login password dibuat mustahil dengan hash `*`. Hindari `!`, karena bisa dianggap akun terkunci saat `UsePAM no`.
- Grup `adm` dan `systemd-journal` untuk membaca log. Tidak masuk `sudo` atau `docker`.
- Kalau `sshd_config` memakai `AllowUsers` atau `AllowGroups`, installer memberi tahu, tidak mengubahnya sendiri.

### Tailscale dan penutupan port SSH

Lakukan manual, bukan oleh installer:

1. Pasang Tailscale di server, laptop, dan HP.
2. Matikan key expiry server di admin console Tailscale.
3. Tes SSH lewat IP Tailscale dari terminal baru.
4. Pastikan konsol darurat dari provider VPS bisa dibuka.
5. Izinkan SSH di `tailscale0`, baru tutup SSH publik. Biarkan sesi lama terbuka.
6. Tes lagi setelah reboot. Cek juga deploy otomatis yang memakai IP publik.

### Watcher

- Wajib HTTPS. Setiap VPS dan setiap HP punya token sendiri yang bisa dicabut.
- Database hanya menyimpan hash token.
- Watcher tidak menyimpan private key SSH.
- Isi push singkat. Detail diambil aplikasi setelah dibuka.

### Server client

Minta izin client sebelum memasang collector. Log bisa memuat data pribadi, jadi sensor sebelum disimpan dan jangan kirim baris log mentah ke watcher.

## Batas sistem

- Mendeteksi, bukan menahan serangan. Penahannya Cloudflare, `limit_req` nginx, dan fail2ban.
- Watcher tahu VPS tidak mengirim kabar, tetapi tidak selalu tahu sebabnya.
- Push bergantung pada layanan Google dan Apple, jadi Telegram tetap menjadi cadangan.
