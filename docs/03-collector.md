# Collector: aveska

Satu binary Go tanpa dependensi runtime, untuk Linux dengan systemd (amd64 dan arm64). Target pemakaian di VPS 2 GB: RAM di bawah 30 MB dan CPU rata-rata di bawah 1%. Ukur di Tahap 2, jangan diasumsikan.

## Perintah

```
aveska serve                              proses utama, dijalankan systemd
aveska query                              dijalankan lewat forced command SSH
aveska doctor                             cek izin, log, service, dan koneksi watcher
sudo aveska install --key "ssh-ed25519 ..."
sudo aveska uninstall [--purge]
sudo aveska key add "ssh-ed25519 ..."
aveska key list
sudo aveska key remove <fingerprint>
sudo aveska watcher add <url> --token-stdin
sudo aveska watcher list
sudo aveska watcher remove <url>
sudo aveska app add <nama> --path <folder> --type laravel|wordpress [--php-log PATH]
aveska app list
sudo aveska app remove <nama>
```

`--token-stdin` menjaga token tidak tersimpan di riwayat shell. Semua perintah yang mengubah sistem harus aman dijalankan ulang dan mendukung `--dry-run`.

## Lokasi file

| Path | Isi | Pemilik dan izin |
|---|---|---|
| `/usr/local/bin/aveska` | Binary | `root:root` 755 |
| `/etc/aveska/config.json` | Service, app, daftar watcher | `root:aveska` 640 |
| `/opt/aveska/.ssh/authorized_keys` | Key HP | `root:root` 644 |
| `/var/lib/aveska/metrics.db` | SQLite, mode WAL | `aveska` 600 |
| `/var/lib/aveska/watchers.json` | Status pengiriman heartbeat | `aveska` 600 |
| `/var/lib/aveska/readers.json` | Hasil pembaca log di sampel terakhir, dibaca `doctor` | `aveska` 600 |

## Sumber data

| Data | Sumber | Catatan |
|---|---|---|
| CPU | `/proc/stat` | Selisih dua sampel; `cpu` tidak termasuk idle, `iowait`, dan `steal`, yang dilaporkan sendiri |
| RAM | `/proc/meminfo` | Pakai `MemAvailable`, bukan `MemFree`; terpakai = total - available, sama dengan `free` |
| Disk | `statfs` pada `/` | Hitung seperti `df`: persen = terpakai / (terpakai + tersedia); sertakan inode, `null` di btrfs |
| Jaringan | `/proc/net/dev` | Abaikan `lo`, `veth*`, `docker*`, `br-*`; tangani counter reset |
| Load, uptime | `/proc/loadavg`, `/proc/uptime` | |
| Service | `systemctl show` atau D-Bus | Hanya nama di konfigurasi |
| Login SSH | journald | Cocokkan `sshd` **dan** `sshd-session`; OpenSSH 9.8+ memisahkan prosesnya |
| OOM | journald kernel | |
| Trafik | access log nginx | Status, jumlah, IP dan path teratas |
| Error | `laravel.log`, log PHP-FPM, `debug.log` WordPress | Dikelompokkan |
| Update paket | simulasi `apt-get -s dist-upgrade`, `/var/lib/apt/lists`, `/run/reboot-required` | Hanya dilaporkan, tidak pernah dipasang |

Installer menawarkan service yang ditemukan, seperti nginx, php-fpm, mysql, mariadb, redis, dan supervisor. Admin memilih.

## Konfigurasi

`/etc/aveska/config.json`. Field yang tidak dikenal diabaikan, jadi tahap berikutnya bisa menambah `apps` dan `watchers`. Kalau file tidak ada, collector berjalan tanpa service. Nama service yang tidak valid atau dobel membuat `serve` berhenti dengan pesan jelas.

```json
{
  "services": ["nginx", "php8.3-fpm", "mysql"],
  "watchers": [{"url": "https://watcher.example.com", "token": "vps_..."}],
  "apps": [
    {"name": "portal-data", "type": "laravel", "path": "/var/www/portal"},
    {"name": "blog", "type": "wordpress", "path": "/srv/blog", "phpLog": "/var/log/php8.3-fpm-blog.log"}
  ],
  "accessLogs": ["/var/log/nginx/access.log"]
}
```

`apps` diisi oleh `aveska app add`. Nama app memakai pola `[a-z0-9-]{1,40}`, dipakai di query `errors <app>` dan di `collectorApp` konfigurasi aplikasi. `app add` memeriksa folder: Laravel harus punya `artisan`, WordPress harus punya `wp-content`. Maksimal 50 app.

| Jenis | Log yang dibaca |
|---|---|
| `laravel` | File `storage/logs/laravel*.log` yang paling baru diubah, jadi channel `single` dan `daily` sama-sama terbaca |
| `wordpress` | `wp-content/debug.log`; aktifkan `WP_DEBUG_LOG` dan matikan `WP_DEBUG_DISPLAY` |
| `phpLog` | Log PHP tambahan, misalnya `php_admin_value[error_log]` pool PHP-FPM app itu |

`accessLogs` berisi access log nginx berformat `combined`. Kalau field ini tidak ada, collector membaca `/var/log/nginx/access.log` bila ada; daftar kosong mematikan statistik trafik. Maksimal 20 file.

`watchers` diisi oleh `aveska watcher add`. Alamat wajib `https`, kecuali `http` ke `127.0.0.1` atau `localhost` untuk uji. Karena file ini memuat token, izinnya tetap `root:aveska` 640.

## Heartbeat

Setiap sampel, sebelum ditulis ke SQLite, collector mengirim `heartbeat.json` ke semua watcher. Setiap watcher dikirimi di goroutine sendiri dengan batas 10 detik, jadi watcher yang lambat atau mati tidak menahan sampel maupun watcher lain. Watcher yang masih sibuk dengan heartbeat sebelumnya dilewati satu putaran. Heartbeat tidak diantrekan: yang gagal digantikan heartbeat berikutnya. Redirect tidak diikuti supaya token tidak terkirim ke host lain.

Log hanya ditulis saat pengiriman berubah dari berhasil ke gagal atau sebaliknya. Status tiap watcher (waktu berhasil terakhir dan error terakhir, tanpa token) ditulis ke `/var/lib/aveska/watchers.json` dan dibaca `doctor`. Daftar watcher dibaca saat start; `watcher add` dan `watcher remove` menjalankan ulang collector.

Service yang tidak dikenal systemd dilaporkan `active: false`. Kalau `systemctl` gagal atau melewati batas 5 detik, `active` bernilai `null`.

## Penyimpanan

- Sampel 60 detik disimpan 7 hari, sekitar 10 ribu baris. Hapus data lama sekali per jam.
- Tabel `samples` menyimpan nilai grafik; tabel `latest` menyimpan JSON snapshot terakhir yang dibaca `query snapshot`. Versi skema ada di `PRAGMA user_version`.
- `serve` membuka database dengan mode WAL dan `busy_timeout` 5 detik; `query` membukanya hanya-baca dan tidak pernah membuat file baru.
- Sampel pertama setelah start belum punya CPU dan jaringan, karena keduanya butuh selisih dua sampel.
- Grafik diringkas menjadi maksimal 288 titik dengan rata-rata dan nilai maksimum, supaya lonjakan tetap terlihat.
- Antrean event untuk watcher dibatasi jumlahnya dan dikirim ulang dengan jeda yang makin panjang.
- Kalau disk penuh, kirim heartbeat lebih dulu dan simpan sampel terbaru di memori. Gagal menulis SQLite tidak boleh menghentikan proses.

## Membaca log

- journald dibaca lewat `journalctl -o json` dengan cursor entri terakhir, karena format file journal tidak punya pembaca Go murni yang stabil dan collector dibangun tanpa cgo. Setiap sampel membaca maksimal 5.000 entri per sumber dan batas waktu 20 detik; sisanya diteruskan sampel berikutnya.
- Pembaca yang melewati batas waktu dilewati sampai selesai, dan pembaca yang gagal tidak menghentikan pembaca lain. Log collector hanya mencatat saat pembaca mulai gagal dan saat pulih.
- Simpan inode dan posisi baca. Tangani rotasi, truncate, dan baris yang belum selesai.
- Batasi jumlah byte per siklus (4 MB per file). Lompati ke akhir file saat pertama kali dipasang. File yang belum ada saat itu dibaca dari awal begitu muncul, karena isinya pasti baru.
- Fingerprint error: kelas exception + pesan tanpa angka, UUID, dan nilai dalam kutip + file asal.
- Sensor email, bearer token, password, dan query string sebelum disimpan. Jangan simpan stack trace penuh.
- Di belakang Cloudflare, nginx harus memakai `real_ip`. Tanpa itu, IP yang tercatat milik Cloudflare; `doctor` memperingatkan kasus ini.
- `doctor` menampilkan perintah `setfacl` yang disarankan kalau log tidak terbaca. Installer tidak mengubah izin folder aplikasi. Untuk Laravel:

```
sudo setfacl -R -m u:aveska:rX /var/www/portal/storage/logs
sudo setfacl -d -m u:aveska:rX /var/www/portal/storage/logs
```

`doctor` membaca hasil itu dari `/var/lib/aveska/readers.json`, yang ditulis collector setiap sampel sebagai user `aveska`, jadi hasilnya sama dengan yang dialami collector.

## Update paket

Collector tidak pernah menjalankan `apt update`, `apt upgrade`, atau reboot. `internal/packages` menjalankan simulasi ini di latar belakang, di luar siklus sampel:

```
LANG=C LC_ALL=C apt-get -s -o Debug::NoLocking=true -o Dir::Cache::pkgcache= -o Dir::Cache::srcpkgcache= dist-upgrade
```

- `-s` berjalan tanpa root dan tidak mengubah apa pun. Cache paket dibangun di memori, karena unit collector tidak bisa menulis `/var/cache/apt`.
- Cek pertama 2 menit setelah `serve` mulai, lalu tiap 6 jam, dan di sampel berikutnya setelah daftar paket berubah. Cek yang gagal diulang setelah 1 jam.
- Batas waktu 60 detik dan keluaran maksimal 2 MB. Cek yang gagal menyimpan hasil lama; log hanya ditulis saat mulai gagal dan saat pulih.
- Hasil terakhir disimpan di tabel `packages` di `metrics.db`, jadi restart tidak mengosongkannya.
- Biaya terukur di Ubuntu 26.04 dengan daftar paket 172 MB: 26 detik dengan `MemoryHigh=64M`, sekitar 14 detik CPU dan RSS 73 MB selama cek. Dengan jadwal tiap 6 jam, itu sekitar 0,07% satu core.
- `doctor` menampilkan hasil cek terakhir dan umur daftar paket, dengan peringatan kalau daftarnya lebih tua dari 7 hari, misalnya karena `apt-daily.timer` mati. Angka RAM cgroup di `doctor` tidak menghitung cache file, karena kernel membebaskannya saat dibutuhkan.

## Queue dan scheduler Laravel

Aplikasi Laravel menyentuh dua file, collector membaca umurnya. Cara ini tidak butuh package atau jaringan.

```php
// routes/console.php (Laravel 11+)
use App\Jobs\AveskaQueueBeat;
use Illuminate\Support\Facades\Schedule;

Schedule::call(fn () => touch(storage_path('framework/aveska-schedule')))->everyMinute();
Schedule::job(new AveskaQueueBeat)->everyMinute();
```

`AveskaQueueBeat` menjalankan `touch(storage_path('framework/aveska-queue'))` di `handle()`. Versi Laravel lama memakai `app/Console/Kernel.php`. Kalau scheduler mati, tanda queue ikut berhenti, jadi laporkan scheduler sebagai penyebab lebih dulu.

Database dicek lewat `/up` oleh watcher. Tambahkan listener `Illuminate\Foundation\Events\DiagnosingHealth` yang menjalankan query ringan, karena `/up` bawaan hanya memastikan aplikasi bisa boot.

## Service systemd

```ini
[Unit]
Description=aveska collector
After=network-online.target
Wants=network-online.target

[Service]
User=aveska
Group=aveska
SupplementaryGroups=adm systemd-journal
ExecStart=/usr/local/bin/aveska serve
Restart=always
RestartSec=5
StateDirectory=aveska
StateDirectoryMode=0700
OOMScoreAdjust=-900
MemoryHigh=64M
MemoryAccounting=yes
CPUAccounting=yes
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=read-only
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectClock=yes
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK

[Install]
WantedBy=multi-user.target
```

Sesuaikan grup kalau distro tidak punya `adm`.

## Tes wajib

- Parser `/proc`, log SSH lama dan baru, log nginx, dan log Laravel memakai fixture.
- Counter jaringan reset, log dirotasi, disk penuh, dan database terkunci.
- `query` menolak `status; id`, `$(id)`, baris baru, argumen berlebih, dan nama app tak dikenal.
- Hasil JSON cocok dengan `contracts/`.
- Keluaran `apt-get -s` dari Ubuntu 24.04 dan Debian 12 memakai fixture; `apt-get` yang hilang, gagal, atau macet tidak menahan sampel.
- Key bertipe salah, dobel, atau berisi baris baru ditolak.
- Tes integrasi: key HP tidak bisa membuka shell, SFTP, atau port forwarding.
