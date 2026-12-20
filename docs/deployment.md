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
- `APP_TIMEZONE=Asia/Jakarta` (zona waktu aplikasi untuk jadwal, laporan, dan tanggal sertifikat; default `Asia/Jakarta` bila tidak diisi, nilai tidak valid membuat server menolak boot)
- `DATABASE_URL=postgres://inpartner:<DB_PASS>@127.0.0.1:5432/inpartner_lms?sslmode=disable`
- `STORAGE_DIR=/var/lib/inpartner-lms/storage`
- `TRUSTED_PROXIES=127.0.0.1,::1`

### Inisialisasi Rilis Pertama, Migrasi & Seed Super Admin

```bash
sudo mkdir -p /opt/inpartner-lms/releases/v1.0.0
sudo install -m 0750 -o inpartner -g inpartner /tmp/inpartner-release/{server,migrate,seed} /opt/inpartner-lms/releases/v1.0.0/
sudo ln -sfn /opt/inpartner-lms/releases/v1.0.0 /opt/inpartner-lms/current
rm -rf /tmp/inpartner-release

# Jalankan migrasi & seed Super Admin awal (idempoten)
sudo -u inpartner bash -c 'set -a; source /etc/inpartner-lms/env; set +a; /opt/inpartner-lms/current/migrate up && /opt/inpartner-lms/current/seed'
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

### Aktifkan Timer Backup Harian

```bash
sudo cp deploy/systemd/inpartner-lms-backup.service /etc/systemd/system/
sudo cp deploy/systemd/inpartner-lms-backup.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now inpartner-lms-backup.timer
sudo systemctl list-timers inpartner-lms-backup.timer
```

Jalankan backup manual pertama untuk verifikasi:

```bash
sudo systemctl start inpartner-lms-backup.service
sudo journalctl -u inpartner-lms-backup.service -n 50 --no-pager
```

---

## 7. Uji Restore End-to-End (`restore-drill.sh`)

Skrip `restore-drill.sh` membuat backup terenkripsi nyata, mendirikan database scratch terisolasi (`inpartner_lms_drill_<timestamp>`), menjalankan `restore.sh`, memverifikasi kecocokan jumlah baris pada seluruh tabel inti (`roles`, `system_settings`, `users`, `courses`, `enrollments`, `assessments`, `certificates`, `audit_logs`) serta jumlah file `STORAGE_DIR`, lalu menghapus database scratch secara otomatis.

```bash
sudo -u inpartner /opt/inpartner-lms/scripts/restore-drill.sh --env-file /etc/inpartner-lms/backup.env
```

Keluaran yang diharapkan di akhir:
```text
[PASS] Restore drill verified: DB row counts and storage files match 100%.
```

Untuk restore penuh ke database target saat insiden nyata:

```bash
sudo systemctl stop inpartner-lms.service
sudo -u inpartner /opt/inpartner-lms/scripts/restore.sh \
  --archive /var/backups/inpartner-lms/inpartner-lms-YYYYMMDDTHHMMSSZ.tar.enc \
  --passphrase-file /etc/inpartner-lms/backup.key \
  --database-url "postgres://inpartner:<DB_PASS>@127.0.0.1:5432/inpartner_lms?sslmode=disable" \
  --storage-dir /var/lib/inpartner-lms/storage \
  --migrate-bin /opt/inpartner-lms/current/migrate \
  --confirm
sudo systemctl start inpartner-lms.service
```

---

## 8. Prosedur Deploy Rilis Baru & Rollback

### Deploy Rilis Baru

```bash
# Unggah binary linux-amd64 hasil `make build-linux` ke /tmp/inpartner-release
sudo /opt/inpartner-lms/scripts/deploy-release.sh v1.0.1 /tmp/inpartner-release
```

Skrip `deploy-release.sh` akan otomatis:
1. Menginstal binary baru ke `/opt/inpartner-lms/releases/v1.0.1/`.
2. Mengambil snapshot DB pra-deploy (`--db-only`).
3. Menjalankan `migrate up`.
4. Mencatat versi sebelumnya ke `/opt/inpartner-lms/.previous_release` dan mengalihkan symlink `current`.
5. Me-restart `inpartner-lms.service` dan memverifikasi `GET /healthz` mengembalikan `{"status":"ok"}`.

### Rollback Cepat

```bash
# Kembali ke versi sebelum deploy terakhir:
sudo /opt/inpartner-lms/scripts/rollback.sh

# Atau tentukan versi eksplisit, dengan opsi --migrate-down bila skema perlu dikembalikan 1 langkah:
sudo /opt/inpartner-lms/scripts/rollback.sh v1.0.0 --migrate-down
```

---

## 9. Checklist Go-Live & Pemantauan Harian

- [ ] `APP_ENV=production` dan `APP_BASE_URL=https://...` aktif di `/etc/inpartner-lms/env` (`chmod 640`).
- [ ] Kredensial awal Super Admin telah diganti dan `SEED_ADMIN_PASSWORD` dihapus dari `/etc/inpartner-lms/env`.
- [ ] HTTPS aktif dengan sertifikat Let's Encrypt valid dan auto-renew (`sudo certbot renew --dry-run` sukses).
- [ ] `inpartner-lms-backup.timer` aktif dan upload offsite (`rclone`/`aws`) berhasil diverifikasi.
- [ ] Kunci `/etc/inpartner-lms/backup.key` tersimpan cadangannya di luar VPS.
- [ ] `restore-drill.sh` berhasil dijalankan dan menunjukkan `[PASS]`.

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
