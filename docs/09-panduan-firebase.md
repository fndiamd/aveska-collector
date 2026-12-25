# Panduan Firebase untuk push

Langkah yang hanya bisa dikerjakan pemilik akun. Tanpa langkah ini, aplikasi dan watcher tetap jalan: alert lewat Telegram, dan switch **Notifikasi HP** di Setelan menulis bahwa push belum diatur di APK ini.

Yang dibutuhkan: akun Google, akses ke VPS watcher, dan PC yang membangun APK. Tidak ada biaya; FCM gratis.

## 1. Buat proyek Firebase

1. Buka https://console.firebase.google.com, pilih **Create a project**.
2. Beri nama, misalnya `aveska`. Google Analytics tidak dibutuhkan; matikan.
3. Catat **Project ID** di **Project settings → General**, misalnya `aveska-12ab3`. Ini nilai `FCM_PROJECT_ID`.

Cloud Messaging API (V1) sudah aktif di proyek baru. Kalau ragu, cek di **Project settings → Cloud Messaging**: baris *Firebase Cloud Messaging API (V1)* harus *Enabled*. API lama (Legacy) tidak dipakai.

## 2. Daftarkan aplikasi Android

1. Di halaman proyek, pilih ikon Android (**Add app**).
2. Package name: `id.aveska.app`. Nama panggilan bebas. SHA-1 tidak dibutuhkan untuk push.
3. Unduh `google-services.json`. Lewati langkah menambah SDK; aplikasi sudah memuatnya.
4. Simpan file itu di luar repo, misalnya `D:\Rahasia\aveska\google-services.json`. Jangan taruh di `D:\Code\aveska`.

## 3. Ubah ke file build

Dari folder aplikasi di PC Windows:

```
cd D:\Code\aveska
dart run tool/firebase_env.dart D:\Rahasia\aveska\google-services.json
```

Perintah ini menulis `firebase.local.json` (sudah di `.gitignore`) berisi empat nilai: API key, app ID, sender ID, dan project ID. Nilai ini ikut di dalam APK dan bukan rahasia server, tetapi tetap jangan di-commit.

## 4. Bangun APK dengan Firebase

```
flutter build apk --release --dart-define-from-file=firebase.local.json
```

APK ada di `build\app\outputs\flutter-apk\app-release.apk`. APK yang dibangun tanpa `--dart-define-from-file` tetap berfungsi, hanya tanpa push.

## 5. Buat service account untuk watcher

1. Buka https://console.cloud.google.com/iam-admin/serviceaccounts dan pilih proyek yang sama.
2. **Create service account**, nama `aveska-watcher`.
3. Di langkah peran, pilih **Firebase Cloud Messaging API Admin**. Jangan beri peran lain.
4. Buka service account itu, tab **Keys → Add key → Create new key → JSON**. File `.json` terunduh sekali; simpan di tempat aman.

Kalau tombol membuat key ditolak dengan pesan kebijakan organisasi (`iam.disableServiceAccountKeyCreation`), akunmu ada di bawah organisasi Google Workspace. Matikan kebijakan itu untuk proyek ini di **IAM → Organization policies**, atau pakai proyek di akun Gmail pribadi.

## 6. Pasang kunci di VPS watcher

Dari PC (ganti nama file dan alamat):

```
scp aveska-12ab3-abcdef.json user@watcher.example.com:/tmp/fcm.json
```

Di VPS watcher:

```
sudo install -o root -g aveska-watcher -m 640 /tmp/fcm.json /etc/aveska-watcher/fcm.json
rm /tmp/fcm.json
sudo nano /etc/aveska-watcher/env          isi FCM_PROJECT_ID=aveska-12ab3
sudo systemctl restart aveska-watcher
sudo aveska-watcher doctor
```

`doctor` harus menulis `[OK] push lewat FCM proyek aveska-12ab3 sebagai aveska-watcher@...`. Kalau file ada di tempat lain, isi `FCM_CREDENTIALS=` dengan path-nya.

Hapus salinan `.json` di folder Unduhan PC setelah tersimpan di pengelola password atau tempat cadangan yang aman.

## 7. Nyalakan push di HP

1. Pasang APK dari langkah 4.
2. Pastikan HP sudah terhubung ke watcher (**Setelan → Pasang watcher**, kode dari `sudo aveska-watcher pair`).
3. Nyalakan **Setelan → Notifikasi HP**, lalu izinkan notifikasi saat Android bertanya.
4. Ketuk **Kirim notifikasi uji**. Notifikasi `[TES]` masuk dalam beberapa detik.
5. `sudo aveska-watcher devices` menampilkan HP itu dengan `push aktif`.

Di Setelan Android → Aplikasi → Aveska → Notifikasi ada dua kategori: **Alert kritis** dan **Alert lain**. Biarkan Alert kritis berbunyi. Kalau HP memakai penghemat baterai yang agresif (Xiaomi, Oppo, Vivo), izinkan Aveska berjalan di latar belakang supaya push tidak tertahan.

## 8. Uji push saat aplikasi ditutup

1. Tutup aplikasi dari daftar aplikasi terbaru.
2. Di VPS yang dipantau: `sudo systemctl stop aveska`.
3. Dalam 2 sampai 3,5 menit masuk `[KRITIS] VPS ... tidak mengirim kabar`.
4. Ketuk notifikasinya. Aplikasi terbuka di detail VPS itu (setelah sidik jari kalau kunci biometrik aktif) dan menampilkan kondisi terakhir dari watcher.
5. `sudo systemctl start aveska`. Notifikasi `[PULIH]` menggantikan notifikasi tadi.

## Watcher rekan

Kalau rekan memakai APK buatanmu dengan watcher miliknya:

1. Rekan membuat service account di proyek Google Cloud miliknya dan mengirim **alamat email** service account itu kepadamu (bukan file key).
2. Di https://console.cloud.google.com/iam-admin/iam proyek Firebase-mu, **Grant access** ke email itu dengan peran **Firebase Cloud Messaging API Admin**.
3. Rekan mengisi `FCM_PROJECT_ID` dengan Project ID milikmu dan memasang file key miliknya sendiri di watchernya.

Cabut aksesnya di halaman IAM yang sama kalau tidak dipakai lagi.

## Mencabut atau mengganti kunci

Kalau file key bocor atau VPS watcher diganti: hapus key di tab **Keys** service account, buat key baru, ulangi langkah 6. Watcher lama langsung tidak bisa mengirim push.
