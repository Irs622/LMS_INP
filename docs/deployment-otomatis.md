# Deploy Otomatis dari Branch Production

Setiap perubahan yang masuk ke `Production` dan lulus CI terpasang sendiri di VPS, biasanya 1 sampai 2 menit setelah CI selesai. Kalau unduhan dari GitHub sedang lambat, bisa sampai sekitar 10 menit; selama itu versi lama tetap jalan.

## Alur

1. Pull request digabung ke `Production`.
2. CI menjalankan semua pemeriksaan dan tes. Kalau ada yang gagal, berhenti di sini.
3. Job `Publish signed production build` menandatangani hasil build dan menaruhnya di GitHub Release `auto-deploy`. Versinya `prod-<nomor CI>-<commit>`.
4. VPS mengecek release itu setiap menit, memeriksa tanda tangannya, mencadangkan database, lalu menjalankan `deploy-release.sh`.

GitHub **tidak menyimpan kredensial VPS**, dan VPS tidak menyimpan kredensial GitHub.

## Pengaman

- **Asal build.** Sebelum menjalankan berkas apa pun, VPS memastikan tanda tangannya berasal dari `ci.yml` di branch `Production` repo ini. Mengganti berkas release dengan tangan tidak membuatnya terpasang.
- **Tidak bisa mundur.** Build bernomor lebih kecil dari yang terakhir dicoba diabaikan.
- **Hak terbatas.** Prosesnya berjalan sebagai user `inpartner-deploy` dalam sandbox systemd, bukan root. User ini hanya boleh start, stop, dan restart `inpartner-lms.service`, dan tidak bisa membaca berkas peserta atau project lain.
- **Skrip tidak ikut diperbarui otomatis.** Isi `/opt/inpartner-lms/scripts` milik root. Kalau folder `deploy/` berubah, jalankan ulang pemasangan di bawah.

Yang tidak dicegah: kode yang sudah digabung ke `Production` berjalan dengan akses ke database LMS. Karena itu branch `Production` harus tetap dilindungi.

## Pemasangan (sekali, sebagai root)

Prasyarat: LMS sudah terpasang (`deployment.md`), Ubuntu 24.04, dan job publish sudah pernah berhasil.

```bash
git clone --depth 1 -b Production https://github.com/inpartnerhub/LMS_INP.git /root/lms-auto-deploy
bash /root/lms-auto-deploy/deploy/scripts/install-auto-deploy.sh
```

Skrip memeriksa server dulu, membuktikan batas hak user barunya, lalu langsung memasang build terbaru. Kalau ada yang tidak beres, jadwal otomatisnya tidak dinyalakan. Aman dijalankan ulang.

## Sehari-hari

```bash
cat /var/lib/inpartner-lms-deploy/status                   # hasil terakhir
journalctl -u inpartner-lms-autodeploy -n 100              # log lengkap
systemctl disable --now inpartner-lms-autodeploy.timer     # jeda
systemctl enable --now inpartner-lms-autodeploy.timer      # nyalakan lagi
```

Kalau `inpartner-lms.service` sengaja dihentikan, deploy menunggu sampai service itu dinyalakan lagi. Isi `ALERT_WEBHOOK_URL` di `backup.env` supaya kegagalan dikirim sebagai pemberitahuan.

## Kalau deploy gagal

| Isi `status` | Keadaan | Tindakan |
|---|---|---|
| `FAILED before deploying` | Aplikasi tidak disentuh | Dicoba lagi tiap 10 menit; baca alasannya di `status` |
| `FAILED to deploy` | Migrasi gagal, rilis lama masih terpasang | Pastikan aplikasi jalan, lalu perbaiki lewat PR baru |
| `FAILED: ... was put back` | Versi baru tidak sehat, versi lama sudah dikembalikan | Perbaiki lewat PR baru |
| `NEEDS A PERSON` | Versi baru tidak sehat dan skema database sudah berubah | Perbaiki lewat PR baru, atau ikuti rollback skema di `deployment.md` §8 |

Setiap build hanya dipasang sekali. Untuk mencoba lagi build yang sama: `rm /var/lib/inpartner-lms-deploy/attempted`.

Sebelum setiap deploy database dicadangkan ke `/var/lib/inpartner-lms-deploy/backups` (5 terakhir, hanya bisa dibaca root dan `inpartner-deploy`). Ini **bukan pengganti backup harian**: tidak terenkripsi, tidak memuat berkas peserta, dan tersimpan di server yang sama.

## Deploy atau rollback manual

`deploy-release.sh` dan `rollback.sh` tetap bisa dijalankan sebagai root. Jeda dulu timernya. Sesudahnya jalankan ulang `install-auto-deploy.sh`, karena berkas yang dibuat root tidak bisa diganti oleh `inpartner-deploy`; sampai itu dilakukan, deploy otomatis menolak berjalan tanpa menyentuh aplikasi.
