# Panduan Deployment & Operasional Production — INPARTNER LMS

Dokumen ini merupakan runbook resmi instalasi, hardening, deployment, backup terenkripsi, uji restore, dan rollback **INPARTNER LMS** pada satu VPS Ubuntu LTS sesuai **ADR-002** dan **PRD §10**.

> **Gate Kesiapan Production (ADR-002):** Deployment **dilarang** dinyatakan siap production sebelum `deploy/scripts/restore-drill.sh` berhasil dieksekusi end-to-end dan lulus 100% pada lingkungan target.

---

## 1. Spesifikasi & Hardening Awal VPS

- **Target VPS:** Ubuntu 22.04 / 24.04 LTS (`2 vCPU`, `4 GB RAM`, `30–40 GB SSD/NVMe`).
- **Topologi Proses:**
  - Nginx (`:80` -> redirect HTTPS, `:443` TLS) meneruskan request ke aplikasi Go di `127.0.0.1:8080`.
  - PostgreSQL 16 native mendengarkan `127.0.0.1:5432` saja.
  - Binary Go tunggal (`server`) dijalankan oleh `systemd` sebagai user non-root `inpartner`.

### Langkah Hardening OS Dasar

```bash
sudo apt update && sudo apt upgrade -y
sudo apt install -y curl ufw fail2ban unattended-upgrades nginx certbot python3-certbot-nginx postgresql-16

# Buat user sistem non-login khusus aplikasi
sudo useradd --system --home /opt/inpartner-lms --shell /usr/sbin/nologin inpartner

# Firewall UFW: hanya izinkan SSH, HTTP, HTTPS
sudo ufw default deny incoming
sudo ufw default allow outgoing
sudo ufw allow OpenSSH
sudo ufw allow 'Nginx Full'
sudo ufw enable
```

---

## 2. Setup PostgreSQL 16 (Localhost Only)

Pastikan `postgresql.conf` hanya mengikat loopback:

```ini
listen_addresses = 'localhost'
```

Buat user dan database `inpartner_lms`:

```bash
sudo -u postgres psql <<'SQL'
CREATE USER inpartner WITH PASSWORD 'CHANGE_ME_STRONG_DB_VALUE';
CREATE DATABASE inpartner_lms OWNER inpartner ENCODING 'UTF8';
REVOKE ALL ON DATABASE inpartner_lms FROM PUBLIC;
SQL
```

---

## 3. Struktur Direktori VPS

```bash
sudo mkdir -p /opt/inpartner-lms/releases /opt/inpartner-lms/scripts
sudo mkdir -p /etc/inpartner-lms
sudo mkdir -p /var/lib/inpartner-lms/storage
sudo mkdir -p /var/backups/inpartner-lms/pre-deploy

sudo chown -R inpartner:inpartner /opt/inpartner-lms /var/lib/inpartner-lms /var/backups/inpartner-lms
sudo chmod 0750 /opt/inpartner-lms /var/lib/inpartner-lms /var/lib/inpartner-lms/storage /var/backups/inpartner-lms
```

---

## 4. Build Binary & Instalasi Awal

Di mesin build/CI yang memiliki Go + Node.js:

```bash
make build-linux
```

Perintah tersebut menghasilkan binary statis Linux amd64 (`CGO_ENABLED=0`) di `bin/linux-amd64/`:
- `server`
- `migrate`
- `seed`

Salin artefak build dan skrip operasional ke VPS:

```bash
scp bin/linux-amd64/{server,migrate,seed} user@vps:/tmp/inpartner-release/
scp deploy/scripts/*.sh user@vps:/tmp/inpartner-scripts/
```

Di VPS:

```bash
sudo install -m 0750 -o inpartner -g inpartner /tmp/inpartner-scripts/*.sh /opt/inpartner-lms/scripts/
rm -rf /tmp/inpartner-scripts
```

### Konfigurasi Environment Production

Salin template `deploy/env/production.env.example` ke `/etc/inpartner-lms/env`:

```bash
sudo cp deploy/env/production.env.example /etc/inpartner-lms/env
sudo chown root:inpartner /etc/inpartner-lms/env
sudo chmod 0640 /etc/inpartner-lms/env
sudo nano /etc/inpartner-lms/env
```

Pastikan variabel penting berikut terisi benar:
- `APP_ENV=production`
- `APP_BASE_URL=https://lms.inpartner.co.id` (wajib `https://`)
- `APP_TIMEZONE=Asia/Jakarta` (zona waktu aplikasi untuk jadwal, laporan, dan tanggal sertifikat; default `Asia/Jakarta` bila tidak diisi, nilai tidak valid membuat server menolak boot). **Catatan tertunda:** template `.env.example` dan `deploy/env/production.env.example` **belum** memuat `APP_TIMEZONE` — tambahkan baris ini manual ke `/etc/inpartner-lms/env` sampai kedua template itu diperbarui. `deploy/env/backup.env.example` sudah memuatnya.
- `DATABASE_URL=postgres://inpartner:<DB_PASS>@127.0.0.1:5432/inpartner_lms?sslmode=disable`
- `STORAGE_DIR=/var/lib/inpartner-lms/storage`
- `TRUSTED_PROXIES=127.0.0.1,::1`
- `OFFSITE_TOOL`/`OFFSITE_REMOTE` di `backup.env` (wajib di production; backup gagal keras bila offsite tidak terkonfigurasi) dan `ALERT_WEBHOOK_URL` untuk alert kegagalan backup (atau keputusan journal-only yang disadari). Template `.env.example`/`production.env.example` belum memuat `APP_TIMEZONE`, `OFFSITE_*`, dan `ALERT_WEBHOOK_URL` — tertunda, tambahkan manual.

**Urutan deploy Batch 1–5:** jalankan SEMUA migration (`00003` daftar ulang, `00004` draft jawaban asesmen, `00005` retry PDF sertifikat, `00006` indeks ekspor CSV, `00007` CSRF token sesi diturunkan) sampai versi terakhir **sebelum** binary Batch 5 melayani traffic. Binary lama tidak boleh melayani traffic di atas skema baru lebih lama dari jendela deploy: khususnya setelah `00007`, sesi baru tidak lagi menyimpan `csrf_token`, jadi rollback binary ke versi sebelum Batch 5 akan memutus login baru — rollback aplikasi setelah migration Batch 5 harus disertai keputusan skema eksplisit (lihat §8), bukan sekadar switch symlink.

### Inisialisasi Rilis Pertama, Migrasi & Seed Super Admin

```bash
sudo mkdir -p /opt/inpartner-lms/releases/v1.0.0
sudo install -m 0750 -o inpartner -g inpartner /tmp/inpartner-release/{server,migrate,seed} /opt/inpartner-lms/releases/v1.0.0/
sudo ln -sfn /opt/inpartner-lms/releases/v1.0.0 /opt/inpartner-lms/current
rm -rf /tmp/inpartner-release

# Jalankan migrasi & seed Super Admin awal (idempoten).
# JANGAN `source` file env sebagai shell code: pakai parser aman env-lib.sh
# (nilai env diperlakukan sebagai teks literal, tidak pernah dieksekusi).
sudo -u inpartner bash -c 'source /opt/inpartner-lms/scripts/env-lib.sh; load_env_file /etc/inpartner-lms/env; /opt/inpartner-lms/current/migrate up && /opt/inpartner-lms/current/seed'
```

> Setelah login pertama kali sebagai Super Admin, segera ubah kredensial awal sesuai paksaan `must_change_password` dan hapus `SEED_ADMIN_PASSWORD` dari `/etc/inpartner-lms/env`.

---

## 5. Systemd Service & Nginx + TLS (Let's Encrypt)

### Pasang Unit Systemd

```bash
sudo cp deploy/systemd/inpartner-lms.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now inpartner-lms.service
sudo systemctl status inpartner-lms.service
curl -fsS http://127.0.0.1:8080/healthz
```

### Pasang Konfigurasi Nginx & Sertifikat TLS

1. Pastikan DNS `A`/`AAAA` domain sudah mengarah ke IP VPS.
2. Terbitkan sertifikat Let's Encrypt (port 80 sementara atau webroot `/var/www/certbot`):

```bash
sudo mkdir -p /var/www/certbot
sudo certbot certonly --nginx -d lms.inpartner.co.id
```

3. Pasang `deploy/nginx/inpartner-lms.conf` (sesuaikan `server_name` dan path sertifikat jika domain berbeda):

```bash
sudo cp deploy/nginx/inpartner-lms.conf /etc/nginx/sites-available/inpartner-lms
sudo ln -sfn /etc/nginx/sites-available/inpartner-lms /etc/nginx/sites-enabled/inpartner-lms
sudo rm -f /etc/nginx/sites-enabled/default
sudo nginx -t
sudo systemctl reload nginx
```

4. Uji endpoint publik & header keamanan:

```bash
curl -I https://lms.inpartner.co.id/
# Pastikan Strict-Transport-Security, Content-Security-Policy, X-Frame-Options: DENY,
# dan X-Content-Type-Options: nosniff tampil tanpa duplikasi.
```

---

## 6. Backup Harian Terenkripsi & Offsite

Backup dienkripsi menggunakan **AES-256-CBC + PBKDF2 (200.000 iterasi)** dengan manifest `SHA256SUMS` internal dan `.sha256` eksternal.

### Setup Kunci & Konfigurasi Backup

```bash
# Buat passphrase enkripsi acak 48-byte (simpan salinan kunci di password manager offline!)
sudo sh -c 'umask 077 && openssl rand -base64 48 > /etc/inpartner-lms/backup.key'
sudo chown inpartner:inpartner /etc/inpartner-lms/backup.key
sudo chmod 0600 /etc/inpartner-lms/backup.key

sudo cp deploy/env/backup.env.example /etc/inpartner-lms/backup.env
sudo chown root:inpartner /etc/inpartner-lms/backup.env
sudo chmod 0640 /etc/inpartner-lms/backup.env
sudo nano /etc/inpartner-lms/backup.env
```

> **Penting:** Simpan salinan `/etc/inpartner-lms/backup.key` di *password manager* organisasi di luar VPS. Tanpa kunci ini, arsip `.tar.enc` tidak dapat didekripsi.

Untuk penyimpanan offsite (contoh Cloudflare R2 / S3-compatible):
- Isi `OFFSITE_TOOL=rclone` (dengan `rclone config` milik user `inpartner`, misalnya remote `r2`) dan `OFFSITE_REMOTE=r2:inpartner-lms-backups/prod`, **atau**
- Isi `OFFSITE_TOOL=aws`, `OFFSITE_REMOTE=s3://inpartner-lms-backups/prod`, dan `AWS_ENDPOINT_URL=...` bila non-AWS S3.

**Kebijakan offsite (fail fast, sebelum dump apa pun):**
- `OFFSITE_TOOL` **wajib dipilih eksplisit** (`rclone`/`aws`/`none`). Template `backup.env.example` sengaja mengosongkannya; kosong/tidak diset = `backup.sh` gagal validasi, bukan diam-diam lokal saja.
- `OFFSITE_TOOL=none` **ditolak** bila `BACKUP_REQUIRE_OFFSITE=1`/`true` (default template) atau `APP_ENV=production`. Di production backup harus keluar dari host.
- `rclone`/`aws` tanpa `OFFSITE_REMOTE` juga ditolak sebelum dump.
- `OFFSITE_TOOL=none` eksplisit hanya untuk backup drill/test lokal yang disengaja (dengan `BACKUP_REQUIRE_OFFSITE=0` dan `APP_ENV` bukan `production`); skrip mencetak peringatan keras.

**Alert kegagalan backup:**
- Kegagalan di tahap mana pun menulis marker `<BACKUP_LOCAL_DIR>/.last-backup-failed` (timestamp/hostname/stage/exit code, tanpa secret) dan backup sukses berikutnya menghapus marker itu.
- Bila `ALERT_WEBHOOK_URL` diisi di `backup.env`, `backup.sh` mengirim POST JSON generik (`event`/`service`/`hostname`/`timestamp_utc`/`stage`/`exit_code`, tanpa secret/URL/path kredensial) via `curl`. Kegagalan webhook hanya diperingatkan, tidak menutupi error backup asli.
- Unit backup punya `OnFailure=inpartner-lms-backup-alert.service`: `backup-alert.sh` log keras ke journal + webhook yang sama, sebagai jaring pengaman untuk kegagalan di luar trap `backup.sh` (OOM, timeout, salah konfigurasi unit).

### Aktifkan Timer Backup Harian

```bash
sudo cp deploy/systemd/inpartner-lms-backup.service /etc/systemd/system/
sudo cp deploy/systemd/inpartner-lms-backup-alert.service /etc/systemd/system/
sudo cp deploy/systemd/inpartner-lms-backup.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now inpartner-lms-backup.timer
sudo systemctl list-timers inpartner-lms-backup.timer
```

Unit backup berjalan dengan sandbox systemd (`NoNewPrivileges`, `PrivateTmp`, `ProtectSystem=strict`, `ProtectHome`, `RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX`): hanya `ReadWritePaths=/var/backups/inpartner-lms` (samakan dengan `BACKUP_LOCAL_DIR` bila diubah) plus config/cache rclone yang bisa ditulis; storage `/var/lib/inpartner-lms/storage` read-only karena restore bukan tugas unit ini. Timer berjalan 02:15 waktu lokal host — samakan timezone VPS dengan `APP_TIMEZONE=Asia/Jakarta`.

Jalankan backup manual pertama untuk verifikasi:

```bash
sudo systemctl start inpartner-lms-backup.service
sudo journalctl -u inpartner-lms-backup.service -n 50 --no-pager
```

---

## 7. Uji Restore End-to-End (`restore-drill.sh`)

Skrip `restore-drill.sh` membuat backup terenkripsi nyata, mendirikan database scratch terisolasi (`inpartner_lms_drill_<timestamp>`), menjalankan `restore.sh`, memverifikasi kecocokan jumlah baris pada seluruh tabel inti (`roles`, `system_settings`, `users`, `courses`, `enrollments`, `assessments`, `certificates`, `audit_logs`) serta jumlah file `STORAGE_DIR`, lalu menghapus database scratch secara otomatis.

Di CI/lingkungan test (`APP_ENV=test`, `BACKUP_REQUIRE_OFFSITE` tidak diset) drill berjalan apa adanya: backup lokal eksplisit `OFFSITE_TOOL=none` dan restore ke database scratch `inpartner_lms_drill_<timestamp>` dengan `--confirm` lama tetap diterima khusus pola scratch itu.

Di **production**, `backup.env` memuat `BACKUP_REQUIRE_OFFSITE=1` sehingga backup lokal drill akan ditolak fail-fast (memang disengaja). Jalankan drill dengan salinan env khusus drill tanpa baris itu — file ini memuat `DATABASE_URL`, jadi `chmod 600` dan hapus setelah selesai:

```bash
sudo install -m 0600 -o inpartner -g inpartner /dev/null /tmp/drill.env
sudo sh -c 'grep -v "^BACKUP_REQUIRE_OFFSITE=" /etc/inpartner-lms/backup.env > /tmp/drill.env'
sudo -u inpartner /opt/inpartner-lms/scripts/restore-drill.sh --env-file /tmp/drill.env
sudo rm -f /tmp/drill.env
```

Keluaran yang diharapkan di akhir:
```text
[PASS] Restore drill verified: DB row counts and storage files match 100%.
```

Untuk restore penuh ke database target saat insiden nyata:

```bash
sudo systemctl stop inpartner-lms.service
# Opsional tapi dianjurkan: validasi dulu tanpa mengubah apa pun
sudo -u inpartner /opt/inpartner-lms/scripts/restore.sh \
  --archive /var/backups/inpartner-lms/inpartner-lms-YYYYMMDDTHHMMSSZ.tar.enc \
  --passphrase-file /etc/inpartner-lms/backup.key \
  --database-url "postgres://inpartner:<DB_PASS>@127.0.0.1:5432/inpartner_lms?sslmode=disable" \
  --storage-dir /var/lib/inpartner-lms/storage \
  --confirm-target inpartner_lms --dry-run
# Restore sungguhan
sudo -u inpartner /opt/inpartner-lms/scripts/restore.sh \
  --archive /var/backups/inpartner-lms/inpartner-lms-YYYYMMDDTHHMMSSZ.tar.enc \
  --passphrase-file /etc/inpartner-lms/backup.key \
  --database-url "postgres://inpartner:<DB_PASS>@127.0.0.1:5432/inpartner_lms?sslmode=disable" \
  --storage-dir /var/lib/inpartner-lms/storage \
  --migrate-bin /opt/inpartner-lms/current/migrate \
  --confirm-target inpartner_lms
sudo systemctl start inpartner-lms.service
```

**Pengaman `restore.sh`:**
- Target hasil parse (host/port/nama database, **tanpa password**), storage dir, dan arsip dicetak sebelum tindakan destruktif apa pun.
- Konfirmasi wajib menyebut nama database persis: `--confirm-target <nama_database>`. `--confirm` polos hanya diterima untuk database scratch drill (`*_drill_*`) dan `*_test` (kompatibilitas `restore-drill.sh`/CI); untuk database lain ditolak dengan instruksi flag yang benar.
- Arsip diverifikasi penuh **sebelum** target disentuh: checksum luar `.sha256` (bila ada), checksum dalam `SHA256SUMS`, `pg_restore --list` untuk `db.dump`, `tar -tzf` untuk `storage.tar.gz`. Arsip berisi storage tanpa `--storage-dir` (dan bukan `--db-only`) ditolak; `--storage-dir` dengan arsip tanpa storage juga ditolak.
- **Backup pre-restore otomatis:** sebelum `pg_restore`, kondisi target saat ini di-dump (`pg_dump` + tar storage target bila ada, lengkap dengan `SHA256SUMS`) ke `<dir arsip>/pre-restore/<db>-<timestamp>/` (atau `--pre-restore-backup-dir <dir>`). Bila backup pengaman ini gagal, restore **batal** sebelum menimpa apa pun — karena itu database target harus sudah ada (kosong tidak apa-apa). Lokasinya dicetak (`PRE_RESTORE_BACKUP_DIR=...`) dan disebut di setiap pesan error sesudahnya, lengkap dengan perintah undo manual. Hapus manual setelah restore terverifikasi.
- `--dry-run` memvalidasi arsip, target, konfirmasi, dan rencana tanpa mengubah apa pun (dekripsi hanya ke direktori staging sementara).

---

## 8. Prosedur Deploy Rilis Baru & Rollback

### Deploy Rilis Baru

```bash
# Unggah binary linux-amd64 hasil `make build-linux` ke /tmp/inpartner-release
sudo /opt/inpartner-lms/scripts/deploy-release.sh v1.0.1 /tmp/inpartner-release
```

Skrip `deploy-release.sh` akan otomatis:
1. Mengambil snapshot pra-deploy **penuh** (database + storage, bukan `--db-only`) ke `/var/backups/inpartner-lms/pre-deploy/`. Snapshot tunduk kebijakan offsite yang sama: di production dengan `OFFSITE_TOOL=none` + `BACKUP_REQUIRE_OFFSITE=1`, deploy gagal di tahap ini sebelum apa pun berubah.
2. Menginstal binary baru ke `/opt/inpartner-lms/releases/v1.0.1/`.
3. Menjalankan `migrate up` (env dibaca parser aman `env-lib.sh` dengan allowlist; password seed tidak ikut ter-export ke proses migrate).
4. Mencatat versi sebelumnya ke `/opt/inpartner-lms/.previous_release` dan mengalihkan symlink `current`.
5. Me-restart `inpartner-lms.service` dan memverifikasi `GET /healthz` mengembalikan `{"status":"ok"}`.

Bila health check gagal, skrip **tidak** melakukan auto-rollback apa pun — terutama skema **tidak** otomatis di-rollback. Pesan error menyebut versi sebelumnya, lokasi snapshot pra-deploy, dan perintah rollback manual yang persis.

### Rollback Cepat

Rollback **aplikasi** (switch symlink + restart + health check) terpisah jelas dari rollback **skema**. Tanpa `--migrate-down`, skema tidak disentuh sama sekali:

```bash
# Kembali ke versi sebelum deploy terakhir (aplikasi saja):
sudo /opt/inpartner-lms/scripts/rollback.sh

# Atau tentukan versi eksplisit (aplikasi saja):
sudo /opt/inpartner-lms/scripts/rollback.sh v1.0.0
```

Rollback skema 1 langkah (`--migrate-down`) hanya bila memang perlu, dan ditolak sebelum apa pun berubah kecuali **ketiganya** terpenuhi:

```bash
sudo /opt/inpartner-lms/scripts/rollback.sh v1.0.0 --migrate-down \
  --confirm-schema-rollback v1.0.0 \
  --backup-file /var/backups/inpartner-lms/pre-deploy/inpartner-lms-YYYYMMDDTHHMMSSZ.tar.enc
```

- `--confirm-schema-rollback <target_version>` harus cocok persis dengan versi tujuan rollback.
- `--backup-file <path>` harus file backup yang ada dan tidak kosong; sidecar `.sha256` di sebelahnya diverifikasi bila ada, dan **wajib ada** bila `APP_ENV=production`.
- Peringatan destruktif selalu dicetak: down migration bisa menghapus data (down `00001` menghapus 23 tabel).
- Di sisi Go, `migrate down` di production ditolak sebelum konek database kecuali env `ALLOW_PRODUCTION_MIGRATE_DOWN=I_UNDERSTAND_SCHEMA_ROLLBACK` diset persis. `rollback.sh` menyetelnya hanya setelah konfirmasi + backup terverifikasi di atas; menjalankan `migrate down` langsung di production tanpa token itu akan ditolak.

---

## 9. Checklist Go-Live & Pemantauan Harian

- [ ] `APP_ENV=production` dan `APP_BASE_URL=https://...` aktif di `/etc/inpartner-lms/env` (`chmod 640`).
- [ ] Kredensial awal Super Admin telah diganti dan `SEED_ADMIN_PASSWORD` dihapus dari `/etc/inpartner-lms/env`.
- [ ] HTTPS aktif dengan sertifikat Let's Encrypt valid dan auto-renew (`sudo certbot renew --dry-run` sukses).
- [ ] `inpartner-lms-backup.timer` aktif dan upload offsite (`rclone`/`aws`) berhasil diverifikasi; `OFFSITE_TOOL` terisi eksplisit dan `BACKUP_REQUIRE_OFFSITE=1` di `backup.env`.
- [ ] `inpartner-lms-backup-alert.service` terpasang (OnFailure) dan `ALERT_WEBHOOK_URL` terisi atau keputusan journal-only disadari.
- [ ] `APP_TIMEZONE=Asia/Jakarta` ada di `/etc/inpartner-lms/env` (template `.env.example`/`production.env.example` belum memuatnya — tertunda).
- [ ] Kunci `/etc/inpartner-lms/backup.key` tersimpan cadangannya di luar VPS.
- [ ] Migration `00003`–`00007` sudah diterapkan sebelum binary Batch 5 melayani traffic; salinan skrip + unit alert terbaru sudah terpasang di VPS.
- [ ] `restore-drill.sh` berhasil dijalankan di VPS target dan menunjukkan `[PASS]` (gate go-live ADR-002).

### Perintah Pemantauan Operasional

```bash
# Log aplikasi Go terstruktur (slog)
sudo journalctl -u inpartner-lms -f

# Status timer & log backup terakhir
sudo systemctl list-timers inpartner-lms-backup.timer
sudo journalctl -u inpartner-lms-backup -n 50 --no-pager

# Kapasitas disk & memori VPS
df -h /var/lib/inpartner-lms /var/backups/inpartner-lms
free -h
```

---

## 10. Parser Env Aman & Pengaman Operasi

Semua skrip operasi (`backup.sh`, `deploy-release.sh`, `rollback.sh`, `backup-alert.sh`) membaca file env lewat `deploy/scripts/env-lib.sh` (`load_env_file <file> [VAR...]`), **bukan** `source`. Isi file tidak pernah dieksekusi: nilai mengandung spasi/`$`/backtick/`;`/`$(...)` diperlakukan sebagai teks literal, baris malformed ditolak dengan nomor baris, dan dengan daftar `VAR` hanya variabel allowlist itu yang di-export (tanpa daftar, hanya variabel yang dikenal proyek — termasuk `APP_TIMEZONE` — yang di-export; `PATH=`/`LD_PRELOAD=` liar di file env tidak bisa membajak skrip). Instal semua `deploy/scripts/*.sh` bersama-sama agar `env-lib.sh` selalu ada di sebelah skrip pemanggilnya. `EnvironmentFile=` systemd tetap dipakai unit — itu diparse systemd, bukan shell, dan tidak berubah.

Ringkasan pengaman: konfirmasi target restore persis + backup pre-restore otomatis + `--dry-run` (§7), syarat bertiga rollback skema + guard Go `migrate down` production (§8), offsite wajib production + alert webhook/marker (§6). Test mandiri tanpa root/network/database: `bash deploy/scripts/ops_guard_test.sh` (stub `pg_dump`/`pg_restore`/`psql`/`openssl`/`curl`/`systemctl`).
