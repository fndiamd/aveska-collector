# Rilis: tag collector dan APK bertanda tangan

## Collector dan watcher

1. Pastikan `main` hijau di CI, termasuk `integration`, `upgrade`, dan `watcher-integration`.
2. Buat tag dan push:

   ```
   git tag -a v0.3.0 -m "v0.3.0"
   git push origin v0.3.0
   ```

3. Workflow `release` menjalankan cek lagi, membangun `aveska` dan `aveska-watcher` untuk amd64 dan arm64, menulis `SHA256SUMS`, lalu membuat GitHub Release.
4. Perbarui `VER=` di `11-panduan-collector.md` kalau contoh versinya sudah tertinggal.

Setelah rilis, ganti nilai bawaan `OLD` di `test/integration/upgrade.sh` ke tag itu. Dengan begitu tes pembaruan di CI selalu dimulai dari rilis yang benar-benar dipakai orang.

## Keystore APK

APK rilis ditandatangani dengan keystore milik pemilik proyek. Android hanya mau memperbarui aplikasi yang ditandatangani key yang sama. **Kalau keystore atau password-nya hilang, versi baru tidak bisa dipasang di atas versi lama.** Setiap pengguna harus uninstall dulu, dan private key SSH di HP ikut hilang.

| File | Lokasi | Isi |
|---|---|---|
| `aveska-upload.jks` | `C:\Users\User\.aveska\` | Keystore PKCS12, alias `upload`, RSA 4096, berlaku 10.000 hari, DN `CN=Aveska` |
| `key.properties` | `C:\Users\User\.aveska\` dan `D:\Code\aveska\android\` | Path keystore, alias, dan password acak |

Sidik jari sertifikat (SHA-256):

```
54:83:AD:69:2D:1B:5B:67:12:9E:E0:31:D6:16:1C:2A:B1:AC:42:83:FE:D3:82:02:5F:A2:43:AE:F9:3A:AD:A3
```

Password dibuat acak dan hanya tersimpan di `key.properties`. Tidak pernah ditampilkan di chat atau log.

**Cadangkan sekarang**, minimal di dua tempat yang terpisah dari laptop ini. Contohnya pengelola password yang menerima lampiran, ditambah flashdisk terenkripsi atau penyimpanan cloud pribadi di dalam arsip terenkripsi. Simpan kedua file bersama-sama. Jangan masukkan ke repo, chat, atau email biasa.

Cek cadangan dengan memulihkannya ke folder lain lalu:

```
C:\dev\jdk17\bin\keytool.exe -list -keystore <salinan>\aveska-upload.jks
```

Masukkan password dari `key.properties`. Sidik jari yang tampil harus sama dengan di atas.

## Bangun APK

`android/app/build.gradle.kts` membaca `android/key.properties`. Kalau file itu tidak ada (CI, clone baru), build release memakai key debug.

Dengan push FCM (setelah langkah 1-2 di `09-panduan-firebase.md`):

```
dart run tool/firebase_env.dart <path>\google-services.json
flutter build apk --release --dart-define-from-file=firebase.local.json
```

Tanpa push:

```
flutter build apk --release
```

Hasilnya `build\app\outputs\flutter-apk\app-release.apk`. Pastikan tanda tangannya benar:

```
C:\dev\android-sdk\build-tools\<versi>\apksigner.bat verify --print-certs build\app\outputs\flutter-apk\app-release.apk
```

Baris `certificate SHA-256 digest` harus sama dengan sidik jari di atas, tanpa titik dua dan dalam huruf kecil.

Naikkan `version` di `pubspec.yaml` (misalnya `0.3.0+3`) sebelum setiap APK yang dibagikan. Android menolak `versionCode` yang tidak naik.

## Pindah dari APK debug

APK yang dipasang sebelum Tahap 10 ditandatangani key debug. APK rilis tidak bisa dipasang di atasnya. Sekali saja:

1. Di aplikasi lama, catat daftar VPS (alamat, port) dan putuskan watcher.
2. Uninstall aplikasi lama. Private key SSH di HP ikut terhapus.
3. Pasang APK rilis, buat key baru, lalu daftarkan di setiap VPS dengan `sudo aveska key add "..."`. Cabut key lama dengan `sudo aveska key remove SHA256:...`.
4. Pasang watcher lagi dengan kode baru dari `sudo aveska-watcher pair`, lalu pilih Pakai konfigurasi watcher. Cabut HP lama dengan `sudo aveska-watcher revoke <id>`.

Setelah itu semua pembaruan APK bisa langsung dipasang di atasnya.
