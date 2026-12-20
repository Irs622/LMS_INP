# Panduan Deployment & Operasional Production — INPARTNER LMS

Runbook resmi instalasi, hardening, deployment, backup terenkripsi, uji restore, rollback, dan monitoring **INPARTNER LMS** pada satu VPS Ubuntu LTS sesuai **ADR-002** dan **PRD §10**.

> **Gate Kesiapan Production (ADR-002):** Deployment **dilarang** dinyatakan siap production sebelum restore drill dari **arsip offsite production dengan passphrase asli** (`restore-drill.sh --offsite`, §7) berhasil end-to-end di VPS target, termasuk boot aplikasi. Drill lokal/CI dengan kunci ephemeral **tidak** memenuhi gate ini.

---

## 1. Spesifikasi & Hardening Awal VPS

- **Target VPS:** Ubuntu 22.04 / 24.04 LTS (`2 vCPU`, `4 GB RAM`, `30–40 GB SSD/NVMe`).
- **Topologi:** Nginx (`:80` → HTTPS, `:443` TLS) → aplikasi Go `127.0.0.1:8080`; PostgreSQL 16 hanya `127.0.0.1:5432`; binary Go dijalankan systemd sebagai user non-root `inpartner`.

```bash
sudo apt update && sudo apt upgrade -y
sudo apt install -y curl ufw fail2ban unattended-upgrades nginx certbot python3-certbot-nginx postgresql-16 util-linux
# util-linux menyediakan flock (wajib untuk lock operasi deploy/backup/restore)

sudo useradd --system --home /opt/inpartner-lms --shell /usr/sbin/nologin inpartner

sudo ufw default deny incoming
sudo ufw default allow outgoing
sudo ufw allow OpenSSH
sudo ufw allow 'Nginx Full'
sudo ufw enable
```

Periksa nama unit PostgreSQL di VPS (berbeda antar packaging):

```bash
systemctl list-units 'postgresql*'
```

Unit aplikasi mengurutkan diri setelah `postgresql.service` **dan** `postgresql@16-main.service` serta hanya `Wants` (bukan `Requires`), jadi nama unit yang berbeda tidak memblokir start aplikasi.

---

## 2. Setup PostgreSQL 16 (Localhost Only)

`postgresql.conf`: `listen_addresses = 'localhost'`

```bash
sudo -u postgres psql <<'SQL'
CREATE USER inpartner WITH PASSWORD 'CHANGE_ME_STRONG_DB_VALUE';
CREATE DATABASE inpartner_lms OWNER inpartner ENCODING 'UTF8';
REVOKE ALL ON DATABASE inpartner_lms FROM PUBLIC;
-- Wajib untuk restore drill (database scratch):
ALTER USER inpartner CREATEDB;
SQL
```

Tanpa `CREATEDB`, `restore-drill.sh` gagal di preflight dengan pesan yang menyebut perintah di atas. Alternatif yang lebih ketat: user drill khusus dengan `CREATEDB` saja, dipakai hanya di `backup.env` saat drill.

---

## 3. Struktur Direktori VPS

```bash
sudo mkdir -p /opt/inpartner-lms/releases /opt/inpartner-lms/scripts
sudo mkdir -p /opt/inpartner-lms/.config/rclone /opt/inpartner-lms/.cache/rclone /opt/inpartner-lms/.aws
sudo mkdir -p /etc/inpartner-lms
sudo mkdir -p /var/lib/inpartner-lms/storage
sudo mkdir -p /var/backups/inpartner-lms/pre-deploy

sudo chown -R inpartner:inpartner /opt/inpartner-lms /var/lib/inpartner-lms /var/backups/inpartner-lms
sudo chmod 0750 /opt/inpartner-lms /var/lib/inpartner-lms /var/lib/inpartner-lms/storage /var/backups/inpartner-lms
sudo chmod 0700 /opt/inpartner-lms/.aws /opt/inpartner-lms/.config/rclone
```

Path config rclone/AWS di atas adalah yang diizinkan sandbox systemd unit backup; jangan pindah tanpa menyesuaikan unit.

---

## 4. Build & Instalasi Awal

```bash
make build-linux VERSION=v1.0.0
```

Menghasilkan **empat** binary statis Linux amd64 di `bin/linux-amd64/`: `server`, `migrate`, `seed`, **`ops`** (helper arsip AEAD untuk script backup/restore; `openssl enc` tidak mendukung cipher AEAD). `VERSION` di-stamp ke binary dan juga ditulis `deploy-release.sh` sebagai file `VERSION` di direktori rilis; `/healthz` melaporkan identitas versi ini.

```bash
scp bin/linux-amd64/{server,migrate,seed,ops} user@vps:/tmp/inpartner-release/
scp deploy/scripts/*.sh user@vps:/tmp/inpartner-scripts/
# di VPS:
sudo install -m 0750 -o inpartner -g inpartner /tmp/inpartner-scripts/*.sh /opt/inpartner-lms/scripts/
rm -rf /tmp/inpartner-scripts
```

### Dua file env — jangan tertukar

| File | Isi | Dibaca oleh |
|---|---|---|
| `/etc/inpartner-lms/env` (dari `deploy/env/production.env.example`) | Konfigurasi **aplikasi**: `APP_*`, `DATABASE_URL`, `STORAGE_DIR`, `SESSION_*` (termasuk `SESSION_IDLE_TIMEOUT_MINUTES`), `API_DOCS_ENABLED`, `TRUSTED_PROXIES`, seed awal | systemd unit aplikasi, `migrate`, `seed` |
| `/etc/inpartner-lms/backup.env` (dari `deploy/env/backup.env.example`) | Konfigurasi **operasi**: `OFFSITE_*`, kredensial AWS/rclone, `ALERT_WEBHOOK_URL`, `BACKUP_*`, `MONITOR_*`, `DRILL_LOGIN_*` | `backup.sh`, `alert.sh`, `monitor.sh`, `restore-drill.sh`, unit backup/monitor/alert |

Variabel offsite/alert yang diisi di file aplikasi **tidak berpengaruh apa-apa** — script hanya membacanya dari `backup.env`. Kedua template sudah memuat `APP_TIMEZONE=Asia/Jakarta`; tidak ada lagi variabel yang harus ditambahkan manual.

Pastikan di `/etc/inpartner-lms/env`: `APP_ENV=production`, `APP_BASE_URL=https://lms.inpartner.co.id`, `APP_TIMEZONE=Asia/Jakarta`, `API_DOCS_ENABLED=false`, `DATABASE_URL=postgres://inpartner:<password>@127.0.0.1:5432/inpartner_lms?sslmode=disable`, `STORAGE_DIR=/var/lib/inpartner-lms/storage`, `TRUSTED_PROXIES=127.0.0.1,::1`. Keduanya `chown root:inpartner`, `chmod 0640`.

Variabel aplikasi terkini (template `production.env.example` adalah sumber kebenarannya): `APP_ENV`, `APP_ADDR`, `APP_BASE_URL`, `APP_TIMEZONE`, `LOG_LEVEL`, `DATABASE_URL`, `STORAGE_DIR`, `SESSION_COOKIE_NAME`, `SESSION_TTL_HOURS`, `SESSION_IDLE_TIMEOUT_MINUTES`, `TRUSTED_PROXIES`, `API_DOCS_ENABLED`, dan seed awal `SEED_ADMIN_*` (hapus passwordnya setelah login pertama). Variabel operasi di `backup.env`: `BACKUP_*`, `OFFSITE_*`, kredensial `AWS_*`/`RCLONE_*`, `ALERT_WEBHOOK_URL`, `MONITOR_*`, `DRILL_LOGIN_*` (lihat template `backup.env.example`).

**Cookie `__Host-`:** di production aplikasi otomatis memberi prefix `__Host-` pada `SESSION_COOKIE_NAME` (mis. `inpartner_session` menjadi `__Host-inpartner_session`); jangan menulis prefix itu manual di env. Deploy pertama yang memperkenalkan prefix ini membuat semua user **logout sekali** (cookie lama tidak lagi dibaca) — umumkan ke pengguna, ini bukan insiden.

**Urutan migration:** jalankan SEMUA migration `00003`–`00010` sampai versi terakhir **sebelum** binary baru melayani traffic (`deploy-release.sh` menghentikan aplikasi selama `migrate up`). Catat `migrate version` sebelum dan sesudah.

### Inisialisasi rilis pertama

```bash
sudo mkdir -p /opt/inpartner-lms/releases/v1.0.0
sudo install -m 0750 -o inpartner -g inpartner /tmp/inpartner-release/{server,migrate,seed,ops} /opt/inpartner-lms/releases/v1.0.0/
echo v1.0.0 | sudo tee /opt/inpartner-lms/releases/v1.0.0/VERSION
sudo ln -sfn /opt/inpartner-lms/releases/v1.0.0 /opt/inpartner-lms/current
rm -rf /tmp/inpartner-release

# JANGAN `source` file env: pakai parser aman env-lib.sh.
sudo -u inpartner bash -c 'source /opt/inpartner-lms/scripts/env-lib.sh; load_env_file /etc/inpartner-lms/env; /opt/inpartner-lms/current/migrate up && /opt/inpartner-lms/current/seed'
```

Setelah login pertama Super Admin, ganti kredensial awal dan hapus `SEED_ADMIN_PASSWORD` dari env.

---

## 5. Systemd & Nginx + TLS

```bash
sudo cp deploy/systemd/inpartner-lms.service deploy/systemd/inpartner-lms-alert.service \
        deploy/systemd/inpartner-lms-backup.service deploy/systemd/inpartner-lms-backup-alert.service \
        deploy/systemd/inpartner-lms-backup.timer \
        deploy/systemd/inpartner-lms-monitor.service deploy/systemd/inpartner-lms-monitor.timer \
        /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now inpartner-lms.service inpartner-lms-backup.timer inpartner-lms-monitor.timer
curl -fsS http://127.0.0.1:8080/healthz   # {"database":"up","status":"ok","version":"v1.0.0"}
```

Unit aplikasi: sandbox (`ProtectSystem=strict`, hanya storage yang writable), `StartLimitBurst=5/300s` sebagai guard crash-loop, `OnFailure=inpartner-lms-alert.service`.

Nginx + TLS:

```bash
sudo mkdir -p /var/www/certbot
sudo certbot certonly --nginx -d lms.inpartner.co.id
sudo cp deploy/nginx/inpartner-lms.conf /etc/nginx/sites-available/inpartner-lms
sudo ln -sfn /etc/nginx/sites-available/inpartner-lms /etc/nginx/sites-enabled/inpartner-lms
sudo rm -f /etc/nginx/sites-enabled/default
sudo nginx -t && sudo systemctl reload nginx
curl -I https://lms.inpartner.co.id/
sudo certbot renew --dry-run
```

Konfigurasi Nginx termasuk OCSP stapling dan `access_log off` pada `/verify` serta `/api/v1/certificates/verify` (token verifikasi di URL tidak boleh masuk log). Selalu `nginx -t` sebelum reload; verifikasi stapling dengan `openssl s_client -connect lms.inpartner.co.id:443 -status`.

---

## 6. Backup Terenkripsi & Offsite

Arsip backup: **AES-256-GCM AEAD** (chunked, terautentikasi, truncation-evident; kunci PBKDF2-HMAC-SHA256 600.000 iterasi dari passphrase file) via binary `ops`, dengan manifest `SHA256SUMS` internal, metadata (`mode`, `has_storage`, manifest hash storage, `schema_version`, `release`), dan sidecar `.sha256` eksternal **wajib**. Arsip lama format openssl AES-256-CBC tetap bisa di-restore (dengan peringatan keras; integritasnya hanya bertumpu checksum).

Jaminan `backup.sh`:

- **Full backup gagal keras** bila `STORAGE_DIR` kosong/tidak ada — tidak pernah diam-diam menjadi DB-only. `--db-only` eksplisit dan tercatat `mode=db-only`.
- Ditulis ke nama temp, **diverifikasi dengan dekripsi penuh** (checksum dalam + metadata), lalu rename atomik; sidecar ditulis dengan cara yang sama. Arsip parsial tidak pernah terlihat dengan nama final.
- Serialisasi `flock` terhadap backup/deploy/rollback/restore lain.
- Secret tidak pernah di argv: kredensial DB via env `PG*`, URL webhook via stdin config curl, passphrase via file, kredensial offsite via env.
- Upload offsite **diverifikasi balik dari remote** (ukuran; untuk aws juga checksum SHA-256), dan retensi offsite (`OFFSITE_RETENTION_DAYS`) memangkas arsip lama. Retensi lokal selalu menyisakan 3 arsip terbaru.
- Sukses menulis `.last-backup-success` (dipakai monitor untuk alert backup basi) dan menghapus marker gagal; gagal menulis `.last-backup-failed` + webhook generik.

Catatan konsistensi: dump DB diambil sebelum tar storage, jadi baris di dump menunjuk file yang ada saat dump; file yang dihapus persis di tengah backup masih bisa balapan. Manifest hash di metadata membuat isi arsip selalu dapat dibuktikan persis.

### Kunci & konfigurasi

```bash
sudo sh -c 'umask 077 && openssl rand -base64 48 > /etc/inpartner-lms/backup.key'
sudo chown inpartner:inpartner /etc/inpartner-lms/backup.key
sudo chmod 0600 /etc/inpartner-lms/backup.key
sudo cp deploy/env/backup.env.example /etc/inpartner-lms/backup.env
sudo chown root:inpartner /etc/inpartner-lms/backup.env
sudo chmod 0640 /etc/inpartner-lms/backup.env
```

Simpan salinan `backup.key` di password manager organisasi **di luar VPS**.

### Kredensial offsite (pilih satu, di `backup.env`)

**rclone:** `OFFSITE_TOOL=rclone`, `OFFSITE_REMOTE=r2:inpartner-lms-backups/prod`, config di `RCLONE_CONFIG=/opt/inpartner-lms/.config/rclone/rclone.conf` (buat dengan `sudo -u inpartner HOME=/opt/inpartner-lms rclone config`). `backup.sh` memvalidasi config terbaca dan remote ada **sebelum** dump.

**aws:** `OFFSITE_TOOL=aws`, `OFFSITE_REMOTE=s3://inpartner-lms-backups/prod`, `AWS_REGION=...`, dan kredensial salah satu dari: `AWS_ACCESS_KEY_ID`+`AWS_SECRET_ACCESS_KEY`(+`AWS_SESSION_TOKEN`) di `backup.env`, **atau** file `AWS_SHARED_CREDENTIALS_FILE=/opt/inpartner-lms/.aws/credentials` (+`AWS_PROFILE`). `AWS_ENDPOINT_URL` untuk R2/MinIO. Tanpa kredensial yang terbaca, backup gagal sebelum dump.

**Kebijakan fail-fast:** `OFFSITE_TOOL` wajib eksplisit (`rclone`/`aws`/`none`); `none` ditolak bila `BACKUP_REQUIRE_OFFSITE=1` atau `APP_ENV=production`; `rclone`/`aws` tanpa `OFFSITE_REMOTE`/kredensial ditolak sebelum dump.

Timer harian 02:15 waktu host (samakan timezone VPS dengan `APP_TIMEZONE`). Verifikasi manual pertama:

```bash
sudo systemctl start inpartner-lms-backup.service
sudo journalctl -u inpartner-lms-backup.service -n 50 --no-pager
```

---

## 7. Uji Restore (`restore-drill.sh`) & Restore Insiden

### Drill — gate production adalah mode offsite

```bash
# GATE go-live: arsip offsite terbaru + passphrase asli + kredensial asli,
# restore ke scratch, verifikasi manifest/schema/material/PDF, boot aplikasi.
# Isi DRILL_LOGIN_EMAIL/DRILL_LOGIN_PASSWORD di backup.env agar login ikut terbukti.
sudo -u inpartner /opt/inpartner-lms/scripts/restore-drill.sh \
  --env-file /etc/inpartner-lms/backup.env --offsite
```

Drill memverifikasi: sidecar + AEAD + checksum dalam + metadata, manifest hash storage, `schema_version` scratch = metadata arsip, file material dan PDF sertifikat dari DB ada di storage hasil restore (PDF berawalan `%PDF`), aplikasi boot di atas DB scratch dan `/healthz` menjawab versi `drill`, serta login smoke (alur CSRF asli) bila `DRILL_LOGIN_*` diisi — bila tidak, dilaporkan `SKIPPED`, bukan lulus.

Mode lain: tanpa flag = backup lokal segar lalu restore (bukti jalur lokal); `--archive <file>` = arsip tertentu. Passphrase yang terkonfigurasi tapi tidak terbaca = **gagal** (tidak ada substitusi ephemeral diam-diam). Kunci ephemeral hanya dengan `--allow-ephemeral-key` di luar production (CI memakai `APP_ENV=test`) dan tidak pernah untuk `--offsite`/`--archive`. User DB butuh `CREATEDB` (§2).

### Restore insiden ke target nyata

Konfirmasi mengikat **host, port, database, dan path storage absolut**:

```bash
# Validasi dulu tanpa mengubah apa pun:
sudo /opt/inpartner-lms/scripts/restore.sh \
  --archive /var/backups/inpartner-lms/inpartner-lms-YYYYMMDDTHHMMSSZ.tar.enc \
  --passphrase-file /etc/inpartner-lms/backup.key \
  --database-url "postgres://inpartner:<DB_PASS>@127.0.0.1:5432/inpartner_lms?sslmode=disable" \
  --storage-dir /var/lib/inpartner-lms/storage \
  --confirm-target 127.0.0.1:5432/inpartner_lms \
  --confirm-storage /var/lib/inpartner-lms/storage \
  --dry-run
# Restore sungguhan (script menghentikan aplikasi dan memverifikasi inactive):
sudo /opt/inpartner-lms/scripts/restore.sh \
  --archive /var/backups/inpartner-lms/inpartner-lms-YYYYMMDDTHHMMSSZ.tar.enc \
  --passphrase-file /etc/inpartner-lms/backup.key \
  --database-url "postgres://inpartner:<DB_PASS>@127.0.0.1:5432/inpartner_lms?sslmode=disable" \
  --storage-dir /var/lib/inpartner-lms/storage \
  --migrate-bin /opt/inpartner-lms/current/migrate \
  --confirm-target 127.0.0.1:5432/inpartner_lms \
  --confirm-storage /var/lib/inpartner-lms/storage
sudo systemctl start inpartner-lms.service
```

Pengaman `restore.sh`: parameter query DSN yang bisa mengalihkan target ditolak (tidak dibuang diam-diam); sidecar `.sha256` **wajib**; ekstraksi tar aman (allowlist, tanpa symlink/hardlink/path-escape) ke staging dan manifest storage diverifikasi **sebelum** DB disentuh; backup pre-restore **terenkripsi AEAD** + sidecar diambil dulu (gagal = batal); `pg_restore --single-transaction --exit-on-error` (gagal = rollback transaksi, bukan setengah ter-restore); swap storage berupa rename setelah DB sukses. `--confirm` polos hanya untuk DB scratch `*_drill_*`/`*_test`.

---

## 8. Deploy Rilis Baru & Rollback

### Deploy

```bash
sudo /opt/inpartner-lms/scripts/deploy-release.sh v1.0.1 /tmp/inpartner-release
```

Urutan (terserialisasi flock operasi): snapshot pra-deploy **penuh** → verifikasi metadata snapshot (`mode=full`, `has_storage=true`, sidecar) → instal rilis (4 binary + `VERSION`) → **stop aplikasi** → `migrate up` → switch symlink → start → health check yang **wajib melaporkan `version=v1.0.1`** (binary lama yang masih menjawab = gagal). Migration tidak pernah berjalan saat binary lama melayani traffic. Bila `migrate up` gagal, rilis lama di-start ulang utuh. Bila health check gagal, tidak ada auto-rollback (terutama skema tidak pernah di-rollback otomatis); pesan error menyebut versi sebelumnya, versi skema sebelum/sesudah, dan perintah rollback manual yang persis.

### Rollback aplikasi

Target **eksplisit wajib**; rollback ke versi yang sedang berjalan ditolak, sehingga menjalankan perintah yang sama dua kali tidak pernah mengulang penurunan skema:

```bash
sudo /opt/inpartner-lms/scripts/rollback.sh v1.0.0
```

Urutan: stop → switch symlink → start → health check versi target. `.previous_release` diperbarui ke versi asal rollback. Tanpa `--migrate-down`, skema tidak disentuh.

### Rollback skema (hanya bila memang perlu)

```bash
sudo /opt/inpartner-lms/scripts/rollback.sh v1.0.0 --migrate-down \
  --schema-from 10 --schema-to 9 \
  --confirm-schema-rollback 'v1.0.0:10->9' \
  --backup-file /var/backups/inpartner-lms/pre-deploy/inpartner-lms-YYYYMMDDTHHMMSSZ.tar.enc
```

Syarat semuanya: `--schema-from` cocok dengan versi skema **hidup** (`migrate version`), token konfirmasi persis `<target>:<from>-><to>`, backup dengan sidecar terverifikasi (wajib di semua environment). Urutan: stop aplikasi → `migrate down-to 9` memakai binary rilis **saat ini** → switch symlink → start → health versi. Rollback skema ke `0` ditolak (down `00001` menghapus 23 tabel; restore backup adalah jalurnya). Di sisi Go, `migrate down`/`down-to` production ditolak tanpa token `ALLOW_PRODUCTION_MIGRATE_DOWN` yang hanya diset `rollback.sh` setelah guard di atas.

**Kebenaran down migration per versi** (jangan berasumsi reversibel):

| Down | Akibat |
|---|---|
| `00010` | Reversibel: composite FK progres/jawaban/draft diganti FK lama dan trigger DELETE audit dibuang (baris audit kembali dapat dihapus; integritas lintas-course/asesmen kembali dijaga aplikasi saja). |
| `00009` | Reversibel: composite FK diganti FK lama; integritas lintas-course kembali dijaga aplikasi saja. |
| `00008` | **Irreversibel**: plaintext token verifikasi sertifikat tidak bisa dipulihkan dari hash — semua link/QR lama mati, token baru acak diterbitkan; rantai hash audit + trigger append-only dibuang. Guard: menolak bila ada sertifikat/audit kecuali ack `allow_destructive_migration_down='00008'` di `system_settings` (baris ack dikonsumsi). Lebih baik roll-forward. |
| `00007` | Semua sesi **dicabut** (semua user login ulang) dan invariant lama dipasang persis (`csrf_token` NOT NULL + constraint nonempty, tanpa default). Tidak ada token plaintext yang bertahan. |
| `00006` | Index saja; reversibel penuh. |
| `00005`/`00004`/`00003` | Menghancurkan state retry PDF / draft jawaban / data daftar-ulang pending. Guard menolak bila data itu ada kecuali ack per-versi di `system_settings`. |
| `00002` | Menghapus seed roles/settings; guard menolak bila user sudah ada kecuali ack. |
| `00001` | Menghapus 23 tabel + semua data; guard ack wajib, dan `rollback.sh` menolak target skema 0. |

Ack destruktif (satu versi per ack, dikonsumsi oleh Down-nya):

```sql
INSERT INTO system_settings (key, value, description)
VALUES ('allow_destructive_migration_down', '00008', 'operator ack <tanggal/alasan>')
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value;
```

---

### API internal di production

API JSON read-only `/api/v1` (ADR-011) ikut ter-deploy bersama binary server dan memakai session cookie yang sama; tidak ada proses/port terpisah. Dokumentasinya (`/api/docs`, `/api/openapi.yaml`) **nonaktif default di production**: pastikan `API_DOCS_ENABLED=false` di `/etc/inpartner-lms/env` dan verifikasi setelah deploy bahwa `GET /api/docs` membalas 404 untuk admin sekalipun, sedangkan `GET /api/v1/health` menjawab JSON. Mengaktifkan docs di production hanya untuk jendela debugging yang disadari, lalu matikan lagi.

## 9. Monitoring & Checklist Go-Live

`inpartner-lms-monitor.timer` menjalankan `monitor.sh` tiap 15 menit: service aktif + deteksi crash-loop (delta `NRestarts`), disk `MONITOR_DISK_PATHS` di bawah `MONITOR_DISK_MAX_PCT`, masa berlaku sertifikat TLS minimal `MONITOR_TLS_MIN_DAYS`, dan kesegaran backup (`.last-backup-success` lebih muda dari `BACKUP_MAX_AGE_HOURS`, tanpa marker gagal). Kegagalan = log journal keras + webhook generik + exit nonzero (memicu `OnFailure` alert). File sertifikat TLS harus terbaca user `inpartner` (direktori `archive/` certbot biasanya 0700 root — beri ACL baca pada `fullchain.pem` atau arahkan `MONITOR_TLS_CERT_FILE` ke salinan terbaca); bila tidak terbaca monitor mengalert `tls_missing`, bukan diam. RPO saat ini ±24 jam (backup harian); naikkan frekuensi timer backup bila organisasi butuh RPO lebih kecil.

- [ ] `APP_ENV=production`, `APP_BASE_URL=https://...`, `API_DOCS_ENABLED=false` di `/etc/inpartner-lms/env` (0640); variabel offsite/alert hanya di `backup.env`.
- [ ] Kredensial Super Admin awal diganti, `SEED_ADMIN_PASSWORD` dihapus dari env.
- [ ] HTTPS + `certbot renew --dry-run` sukses, `nginx -t` bersih, stapling terverifikasi.
- [ ] Timer backup + monitor aktif; upload offsite terverifikasi dari remote; `OFFSITE_TOOL` eksplisit, `BACKUP_REQUIRE_OFFSITE=1`.
- [ ] `ALERT_WEBHOOK_URL` terisi di `backup.env` (atau keputusan journal-only disadari).
- [ ] `backup.key` tersimpan di luar VPS.
- [ ] Migration `00003`–`00010` diterapkan sebelum binary baru melayani traffic; `migrate version` tercatat; script + unit + binary `ops` terbaru terpasang.
- [ ] `restore-drill.sh --offsite` lulus di VPS target termasuk boot (dan login bila `DRILL_LOGIN_*` diisi) — gate ADR-002.
- [ ] UAT lokal semua role + smoke test HTTPS publik setelah deploy (termasuk `/healthz`, login, katalog, `/api/v1/health`, dan `/api/docs` 404 di production).
- [ ] Pengguna diberi tahu kemungkinan logout sekali bila ini deploy pertama dengan cookie `__Host-`.

Pemantauan harian:

```bash
sudo journalctl -u inpartner-lms -f
sudo systemctl list-timers 'inpartner-lms-*'
sudo journalctl -u inpartner-lms-backup -u inpartner-lms-monitor -n 50 --no-pager
df -h /var/lib/inpartner-lms /var/backups/inpartner-lms
```

---

## 10. Parser Env Aman & Test Operasi

Semua script operasi membaca file env lewat `deploy/scripts/env-lib.sh` (`load_env_file <file> [VAR...]`), **bukan** `source`: isi file tidak pernah dieksekusi, baris malformed ditolak dengan nomor baris, dan hanya variabel allowlist/dikenal (termasuk `API_DOCS_ENABLED`, `SESSION_IDLE_TIMEOUT_MINUTES`, kredensial AWS/rclone, `MONITOR_*`) yang di-export — `PATH=`/`LD_PRELOAD=` liar tidak bisa membajak script. Helper bersama di file yang sama menjamin secret tidak masuk argv (PG* env, curl stdin config, passphrase file), lock `flock`, verifikasi sidecar wajib, dan health check identitas versi. Instal semua `deploy/scripts/*.sh` bersama-sama agar `env-lib.sh` selalu ada di sebelah pemanggilnya.

Test mandiri tanpa root/network/database (stub pg/curl/systemctl/rclone/aws; binary `ops` asli dibangun dari Go):

```bash
bash deploy/scripts/ops_guard_test.sh
```
