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
sudo aveska app add <nama> --path <folder> --type laravel|wordpress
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

Installer menawarkan service yang ditemukan, seperti nginx, php-fpm, mysql, mariadb, redis, dan supervisor. Admin memilih.

## Konfigurasi

`/etc/aveska/config.json`. Field yang tidak dikenal diabaikan, jadi tahap berikutnya bisa menambah `apps` dan `watchers`. Kalau file tidak ada, collector berjalan tanpa service. Nama service yang tidak valid atau dobel membuat `serve` berhenti dengan pesan jelas.

```json
{
  "services": ["nginx", "php8.3-fpm", "mysql"],
  "watchers": [{"url": "https://watcher.example.com", "token": "vps_..."}]
}
```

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

- Simpan inode dan posisi baca. Tangani rotasi, truncate, dan baris yang belum selesai.
- Batasi jumlah byte per siklus. Lompati ke akhir file saat pertama kali dipasang.
- Fingerprint error: kelas exception + pesan tanpa angka, UUID, dan nilai dalam kutip + file asal.
- Sensor email, bearer token, password, dan query string sebelum disimpan. Jangan simpan stack trace penuh.
- Di belakang Cloudflare, nginx harus memakai `real_ip`. Tanpa itu, IP yang tercatat milik Cloudflare; `doctor` memperingatkan kasus ini.
- `doctor` menampilkan perintah `setfacl` yang disarankan kalau log tidak terbaca. Installer tidak mengubah izin folder aplikasi.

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

[Install]
WantedBy=multi-user.target
```

Sesuaikan grup kalau distro tidak punya `adm`.

## Tes wajib

- Parser `/proc`, log SSH lama dan baru, log nginx, dan log Laravel memakai fixture.
- Counter jaringan reset, log dirotasi, disk penuh, dan database terkunci.
- `query` menolak `status; id`, `$(id)`, baris baru, argumen berlebih, dan nama app tak dikenal.
- Hasil JSON cocok dengan `contracts/`.
- Key bertipe salah, dobel, atau berisi baris baru ditolak.
- Tes integrasi: key HP tidak bisa membuka shell, SFTP, atau port forwarding.
