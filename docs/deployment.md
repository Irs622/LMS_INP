# Panduan Deployment & Operasional Production — INPARTNER LMS

Runbook resmi instalasi, hardening, deployment, backup terenkripsi, uji restore, rollback, dan monitoring **INPARTNER LMS** pada satu VPS Ubuntu LTS sesuai **ADR-002** dan **PRD §10**.

> **Server yang sudah dipakai project lain (cPanel/Apache):** panduan ini mengasumsikan VPS kosong dengan Nginx. Ikuti dulu [deployment-cpanel.md](deployment-cpanel.md), yang menyebut langkah mana yang diganti atau dilewati.

> **Gate Kesiapan Production (ADR-002):** Deployment **dilarang** dinyatakan siap production sebelum restore drill dari **arsip offsite production dengan passphrase asli** (`restore-drill.sh --offsite`, §7) berhasil end-to-end di VPS target, termasuk boot aplikasi. Drill lokal/CI dengan kunci ephemeral **tidak** memenuhi gate ini.

---

## 1. Spesifikasi & Hardening Awal VPS

- **Target VPS:** Ubuntu 22.04 / 24.04 LTS (`2 vCPU`, `4 GB RAM`, `30–40 GB SSD/NVMe`).
- **Topologi:** Nginx (`:80` → HTTPS, `:443` TLS) → aplikasi Go `127.0.0.1:8080`; PostgreSQL 16 hanya `127.0.0.1:5432`; binary Go dijalankan systemd sebagai user non-root `inpartner-lms`.

```bash
sudo apt update && sudo apt upgrade -y
sudo apt install -y curl ufw fail2ban unattended-upgrades nginx certbot python3-certbot-nginx postgresql-16 util-linux
# util-linux menyediakan flock (wajib untuk lock operasi deploy/backup/restore)

# User khusus LMS: jangan dipakai bersama aplikasi lain, karena user ini bisa
# membaca kredensial database, kunci backup, dan berkas peserta.
sudo useradd --system --home /opt/inpartner-lms --shell /usr/sbin/nologin inpartner-lms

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
CREATE DATABASE inpartner_lms ENCODING 'UTF8';
REVOKE ALL ON DATABASE inpartner_lms FROM PUBLIC;
SQL
# 1. Buat tiga role dan password-nya langsung di server. \password meminta input,
#    jadi password tidak masuk berkas, history, log, maupun argv. Pakai password acak
#    dari `openssl rand -hex 24` (tanpa karakter khusus, karena dipakai di DATABASE_URL).
sudo -u postgres psql
#   CREATE ROLE inpartner_migrate LOGIN;
#   CREATE ROLE inpartner_app LOGIN;
#   CREATE ROLE inpartner_backup LOGIN;
#   \password inpartner_migrate
#   \password inpartner_app
#   \password inpartner_backup
#   \q
#    Lalu terapkan hak aksesnya sebelum migration pertama. Salin dulu folder deploy/
#    dari komputer kerja: scp -r deploy user@vps:
#    Semua perintah yang memakai deploy/... di panduan ini dijalankan dari home di VPS.
sudo -u postgres psql -d inpartner_lms < deploy/sql/roles.sql
# 2. Pastikan database dimiliki inpartner_migrate (atau buat dengan OWNER inpartner_migrate):
sudo -u postgres psql -c "ALTER DATABASE inpartner_lms OWNER TO inpartner_migrate;"
# 3. Setelah migration pertama dijalankan lewat /etc/inpartner-lms/migrate.env,
#    jalankan ulang roles.sql agar grant tabel & verifikasi append-only audit_logs diterapkan:
sudo -u postgres psql -d inpartner_lms < deploy/sql/roles.sql
```

`deploy/sql/roles.sql` hanya berisi aturan hak akses dan aman di repo publik. **Password asli, dump, dan data tidak pernah masuk repo**: password hanya ada di `/etc/inpartner-lms/*.env` di server.

**Tiga role, bukan satu owner untuk semua** (`deploy/sql/roles.sql`, jalankan ulang setelah deploy yang menambah tabel): `inpartner_migrate` pemilik skema (hanya deploy/migrate/restore), `inpartner_app` DML aplikasi dengan `audit_logs` hanya `SELECT+INSERT` (tidak bisa UPDATE/DELETE/TRUNCATE audit, tidak bisa menonaktifkan trigger append-only), `inpartner_backup` SELECT-only + `CREATEDB` untuk scratch drill. Tanpa pemisahan ini, kredensial aplikasi sendiri bisa merusak rantai audit dan hash chain hanya membuktikan integritas terhadap pihak lain. `DATABASE_URL` di `env` menunjuk `inpartner_app`, di `backup.env` menunjuk `inpartner_backup`; `backup.sh` memperingatkan bila role backup ternyata superuser/owner/bisa menulis audit. Tanpa `CREATEDB` pada role backup, `restore-drill.sh` gagal di preflight dengan pesan yang menyebut perintah grant-nya.

---

## 3. Struktur Direktori VPS

```bash
sudo mkdir -p /opt/inpartner-lms/releases /opt/inpartner-lms/scripts
sudo mkdir -p /opt/inpartner-lms/.config/rclone /opt/inpartner-lms/.cache/rclone /opt/inpartner-lms/.aws
sudo mkdir -p /etc/inpartner-lms
sudo mkdir -p /var/lib/inpartner-lms/storage
sudo mkdir -p /var/backups/inpartner-lms/pre-deploy

sudo chown -R inpartner-lms:inpartner-lms /opt/inpartner-lms /var/lib/inpartner-lms /var/backups/inpartner-lms
sudo chmod 0750 /opt/inpartner-lms /var/lib/inpartner-lms /var/lib/inpartner-lms/storage /var/backups/inpartner-lms
sudo chmod 0700 /opt/inpartner-lms/.aws /opt/inpartner-lms/.config/rclone
```

Path config rclone/AWS di atas adalah yang diizinkan sandbox systemd unit backup; jangan pindah tanpa menyesuaikan unit.

---

## 4. Build & Instalasi Awal

```bash
make build-linux VERSION=v1.0.0
```

Menghasilkan **empat** binary statis Linux amd64 di `bin/linux-amd64/`: `server`, `migrate`, `seed`, **`ops`** (helper arsip AEAD untuk script backup/restore; `openssl enc` tidak mendukung cipher AEAD). `VERSION` di-stamp ke binary dan **itulah identitas rilis yang otoritatif** (`server version` / `ops version`); file `VERSION` di direktori rilis hanya fallback untuk binary lama tanpa stamp dan tidak pernah menimpa stamp. `deploy-release.sh` menolak artifact yang stamp-nya tidak cocok dengan versi yang di-deploy, dan metadata backup mengambil identitas dari binary terpasang, bukan file.

```bash
# Simpan di home, bukan /tmp: /tmp bisa ditulis semua user, padahal berkas ini
# dijalankan root, dan di sebagian server /tmp dipasang noexec.
ssh user@vps 'mkdir -p -m 0700 inpartner-release'
scp bin/linux-amd64/{server,migrate,seed,ops} user@vps:inpartner-release/
# di VPS, dari home (folder deploy/ sudah disalin di §2):
sudo install -m 0750 -o inpartner-lms -g inpartner-lms deploy/scripts/*.sh /opt/inpartner-lms/scripts/
```

### Tiga file env — jangan tertukar

| File | Isi | Dibaca oleh |
|---|---|---|
| `/etc/inpartner-lms/env` (dari `deploy/env/production.env.example`) | Konfigurasi **aplikasi**: `APP_*`, `DATABASE_URL` (`inpartner_app`), `DB_MAX_CONNS`, `DB_MIN_CONNS`, `STORAGE_DIR`, `SESSION_*` (termasuk `SESSION_IDLE_TIMEOUT_MINUTES`), `API_DOCS_ENABLED`, `TRUSTED_PROXIES`, seed awal | systemd unit aplikasi, `seed` |
| `/etc/inpartner-lms/migrate.env` (dari `deploy/env/migrate.env.example`) | Konfigurasi **DDL/migrasi**: `APP_ENV`, `APP_BASE_URL` (sama dengan file aplikasi), `DATABASE_URL` (`inpartner_migrate`). **Wajib `chown root:root` & `chmod 0600`** | `deploy-release.sh`, `rollback.sh` (`--migrate-down`), `restore.sh` |
| `/etc/inpartner-lms/backup.env` (dari `deploy/env/backup.env.example`) | Konfigurasi **operasi**: `OFFSITE_*`, kredensial AWS/rclone, `ALERT_WEBHOOK_URL`, `BACKUP_*`, `MONITOR_*`, `DRILL_LOGIN_*` | `backup.sh`, `alert.sh`, `monitor.sh`, `restore-drill.sh`, unit backup/monitor/alert |

Variabel offsite/alert yang diisi di file aplikasi **tidak berpengaruh apa-apa** — script hanya membacanya dari `backup.env`. Kedua template sudah memuat `APP_TIMEZONE=Asia/Jakarta`; tidak ada lagi variabel yang harus ditambahkan manual.

Pastikan di `/etc/inpartner-lms/env`: `APP_ENV=production`, `APP_BASE_URL=https://lms.inpartner.co.id`, `APP_TIMEZONE=Asia/Jakarta`, `API_DOCS_ENABLED=false`, `DATABASE_URL=postgres://inpartner_app:<password>@127.0.0.1:5432/inpartner_lms?sslmode=disable`, `DB_MAX_CONNS=10`, `DB_MIN_CONNS=2`, `STORAGE_DIR=/var/lib/inpartner-lms/storage`, `TRUSTED_PROXIES=127.0.0.1,::1`. Keduanya `chown root:inpartner-lms`, `chmod 0640`.

**Penyesuaian pool koneksi PostgreSQL (`DB_MAX_CONNS` / `DB_MIN_CONNS`):** default aplikasi adalah `DB_MAX_CONNS=10` (rentang valid `1..200`) dan `DB_MIN_CONNS=2` (rentang valid `0..DB_MAX_CONNS`). Untuk VPS standar (`2 vCPU`, `4 GB RAM`), nilai default sudah memadai; naikkan `DB_MAX_CONNS` secara bertahap hanya jika metrik atau latency antrean koneksi meningkat, sambil memastikan totalnya tetap di bawah `max_connections` PostgreSQL (sisakan margin untuk `migrate`, `backup`, dan koneksi admin).

Variabel aplikasi terkini (template `production.env.example` adalah sumber kebenarannya): `APP_ENV`, `APP_ADDR`, `APP_BASE_URL`, `APP_TIMEZONE`, `LOG_LEVEL`, `DATABASE_URL`, `DB_MAX_CONNS`, `DB_MIN_CONNS`, `STORAGE_DIR`, `SESSION_COOKIE_NAME`, `SESSION_TTL_HOURS`, `SESSION_IDLE_TIMEOUT_MINUTES`, `TRUSTED_PROXIES`, `API_DOCS_ENABLED`, `MFA_ENCRYPTION_KEY` (opsional, 32-byte hex 64 char / base64 untuk TOTP MFA #19), dan seed awal `SEED_ADMIN_*` (hapus passwordnya setelah login pertama). Variabel operasi di `backup.env`: `BACKUP_*`, `OFFSITE_*`, kredensial `AWS_*`/`RCLONE_*`, `ALERT_WEBHOOK_URL`, `MONITOR_*`, `DRILL_LOGIN_*` (lihat template `backup.env.example`).

**Cookie `__Host-`:** di production aplikasi otomatis memberi prefix `__Host-` pada `SESSION_COOKIE_NAME` (mis. `inpartner_session` menjadi `__Host-inpartner_session`); jangan menulis prefix itu manual di env. Deploy pertama yang memperkenalkan prefix ini membuat semua user **logout sekali** (cookie lama tidak lagi dibaca) — umumkan ke pengguna, ini bukan insiden.

**Urutan migration:** jalankan SEMUA migration `00003`–`00014` sampai versi terakhir **sebelum** binary baru melayani traffic (`deploy-release.sh` menghentikan aplikasi selama `migrate up`). Catat `migrate version` sebelum dan sesudah.

### Inisialisasi rilis pertama

```bash
sudo mkdir -p /opt/inpartner-lms/releases/v1.0.0
sudo install -m 0750 -o inpartner-lms -g inpartner-lms ~/inpartner-release/{server,migrate,seed,ops} /opt/inpartner-lms/releases/v1.0.0/
echo v1.0.0 | sudo tee /opt/inpartner-lms/releases/v1.0.0/VERSION
sudo ln -sfn /opt/inpartner-lms/releases/v1.0.0 /opt/inpartner-lms/current
rm -rf ~/inpartner-release

# JANGAN `source` file env: pakai parser aman env-lib.sh.
# Migrasi memakai migrate.env (inpartner_migrate); seed memakai env (inpartner_app):
sudo bash -c 'source /opt/inpartner-lms/scripts/env-lib.sh; load_env_file /etc/inpartner-lms/migrate.env; /opt/inpartner-lms/current/migrate up'
sudo -u postgres psql -d inpartner_lms < deploy/sql/roles.sql
sudo -u inpartner-lms bash -c 'source /opt/inpartner-lms/scripts/env-lib.sh; load_env_file /etc/inpartner-lms/env; /opt/inpartner-lms/current/seed'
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

Unit aplikasi: sandbox (`ProtectSystem=strict`, hanya storage yang writable), `StartLimitBurst=10/300s` sebagai guard crash-loop, `OnFailure=inpartner-lms-alert.service`.

Nginx + TLS — **urutan bootstrap wajib**: site penuh mereferensikan file sertifikat yang belum ada, jadi memasangnya sebelum certbot membuat `nginx -t` gagal (chicken-and-egg). Pakai site HTTP-only dulu:

```bash
sudo mkdir -p /var/www/certbot
# 1. Site bootstrap HTTP-only (hanya acme-challenge):
sudo cp deploy/nginx/inpartner-lms-bootstrap.conf /etc/nginx/sites-available/inpartner-lms
sudo ln -sfn /etc/nginx/sites-available/inpartner-lms /etc/nginx/sites-enabled/inpartner-lms
sudo rm -f /etc/nginx/sites-enabled/default
sudo nginx -t && sudo systemctl reload nginx
# 2. Terbitkan sertifikat via webroot (dengan deploy-hook agar nginx reload otomatis saat renewal):
sudo certbot certonly --webroot -w /var/www/certbot -d lms.inpartner.co.id --deploy-hook "systemctl reload nginx"
# 3. Ganti dengan site penuh, validasi, reload:
sudo cp deploy/nginx/inpartner-lms.conf /etc/nginx/sites-available/inpartner-lms
sudo nginx -t && sudo systemctl reload nginx
curl -I https://lms.inpartner.co.id/
# 4. Renewal harus terbukti sebelum go-live (webroot tetap bekerja lewat
#    location acme-challenge di server port-80 site penuh):
sudo certbot renew --dry-run
```

Validasi artefak deploy tanpa VPS: `make validate-deploy` (`nginx -t` kedua site dengan sertifikat dummy + uji langsung bahwa token verifikasi tidak masuk log Nginx + `systemd-analyze verify` semua unit; CI menjalankannya dengan `VALIDATE_DEPLOY_REQUIRE=1`).

Konfigurasi Nginx termasuk OCSP stapling dan `access_log off` dan `error_log /dev/null` pada `/verify` serta `/api/v1/certificates/verify`, di port 80 maupun 443 (token verifikasi di URL tidak boleh masuk log; permintaan itu tetap tercatat di log aplikasi dengan token disamarkan). Header `Host` dipaku ke `$server_name` (tidak memantulkan Host dari request), location aplikasi memakai `proxy_buffering off` + `proxy_cache off` (unduhan besar/HTMX tidak ditahan buffer disk), dan `/static/` meneruskan tepat satu `Cache-Control` dari aplikasi Go — satu-satunya pihak yang tahu hash konten yang berlaku (`immutable` setahun hanya untuk `?v=<hash persis>`; URL lain `must-revalidate`; Nginx tidak menimpa header ini). `APP_ADDR` production dipaksa loopback oleh validasi config, dan file lock operasi (`.ops.lock`) selalu `0660` grup aplikasi, tidak pernah world-writable. Selalu `nginx -t` sebelum reload; verifikasi stapling dengan `openssl s_client -connect lms.inpartner.co.id:443 -status`.

**Uji beban kuis sebelum kelas besar:** `scripts/loadtest-quiz.sh -users 100` mensimulasikan satu kelas (login, kuis dengan autosave, kirim bersamaan, unduh sertifikat) lewat HTTPS dan konfigurasi Nginx di atas, lalu mencocokkan jawaban, skor, dan sertifikat di database. Di komputer kerja skrip ini memakai container sementara; untuk VPS, bangun binary Linux dengan `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o <folder>/ ./cmd/server ./cmd/migrate ./cmd/loadtest-quiz`, salin bersama repo, lalu ikuti petunjuk di awal skrip. Skrip hanya menerima database berakhiran `_test`; jalankan di luar jam kelas.

**Log lama yang memuat token (#29):** server yang pernah memakai konfigurasi sebelumnya bisa menyimpan token di log Nginx. Setelah konfigurasi baru aktif, cari berkasnya (perintah ini hanya menampilkan nama berkas, bukan token):

```bash
sudo zgrep -lE '/verify/[A-Za-z0-9_-]{16,}' /var/log/nginx/*.log*
```

Jika ada hasil, hapus berkas tersebut sesuai kebijakan retensi (untuk log yang sedang aktif: `sudo truncate -s 0 <berkas>`), termasuk salinannya di backup atau pengumpul log. Bila log itu sempat dibaca pihak yang tidak berwenang, minta pemilik sertifikat membuat tautan baru dari halaman **Sertifikat Saya**; tautan lama langsung tidak berlaku.

**Health check dalam (`/healthz`):** `status:ok` hanya bila DB menjawab, versi skema hidup **persis** sama dengan skema yang diharapkan binary (`expected_schema`), transaksi tulis yang di-rollback berhasil, dan storage bisa ditulis user aplikasi. Skema tak cocok / storage milik root / jalur tulis rusak = `503 degraded` dengan field `schema`/`storage`/`write` — rollback atau restore yang setengah benar tidak lagi dinyatakan sehat.

---

## 6. Backup Terenkripsi & Offsite

Arsip backup: **AES-256-GCM AEAD** (chunked, terautentikasi, truncation-evident; kunci PBKDF2-HMAC-SHA256 600.000 iterasi dari passphrase file) via binary `ops`, dengan manifest `SHA256SUMS` internal, metadata (`mode`, `has_storage`, manifest hash storage, `schema_version`, `release`), dan sidecar `.sha256` eksternal **wajib**. Arsip lama format openssl AES-256-CBC tetap bisa di-restore (dengan peringatan keras; integritasnya hanya bertumpu checksum).

Jaminan `backup.sh`:

- **Full backup gagal keras** bila `STORAGE_DIR` kosong/tidak ada — tidak pernah diam-diam menjadi DB-only. `--db-only` eksplisit dan tercatat `mode=db-only`.
- Ditulis ke nama temp, **diverifikasi dengan dekripsi penuh** (checksum dalam + metadata), lalu rename atomik; sidecar ditulis dengan cara yang sama. Arsip parsial tidak pernah terlihat dengan nama final.
- Serialisasi `flock` terhadap backup/deploy/rollback/restore lain.
- Secret tidak pernah di argv: kredensial DB via env `PG*`, URL webhook via stdin config curl, passphrase via file, kredensial offsite via env.
- Upload offsite **diverifikasi balik dari remote**: aws wajib ukuran + checksum SHA-256 + verifikasi sidecar `.sha256` (tanpa checksum dari endpoint = gagal, bukan lolos diam-diam; prefix S3 boleh kosong), rclone ukuran via `lsjson --stat` + sidecar `.sha256` + `hashsum` bila backend mendukung. Retensi offsite (`OFFSITE_RETENTION_DAYS`) memangkas arsip lama dengan **pagination** listing S3 sambil **selalu menyisakan minimal `OFFSITE_MIN_KEEP` (default 3) arsip terbaru** beserta sidecar-nya. Retensi lokal selalu menyisakan 3 arsip terbaru. Aktifkan bucket versioning / Object Lock di provider S3/R2 untuk proteksi tambahan terhadap penghapusan tidak sengaja.
- Passphrase dengan izin selain `0600`/`0400` **gagal keras (fail-fast)** di `APP_ENV=production` sebelum dump dijalankan, dan ruang disk bebas di direktori output diperiksa (`BACKUP_MIN_FREE_MB`, default 100 MiB).
- Manifest storage dihitung dari **byte `storage.tar.gz` di dalam arsip**, bukan walk ulang direktori hidup sesudah tar — file yang berubah di tengah backup tidak lagi membuat backup sukses gagal restore. Symlink/file non-reguler di storage **menolak backup sebelum dump** (arsip seperti itu tidak akan pernah bisa di-restore; dereference ditolak karena bisa menarik file di luar storage).
- Passphrase minimum **16 karakter** untuk arsip baru (preflight sebelum dump; arsip lama ber-passphrase pendek tetap bisa di-restore, dengan peringatan rotasi).
- **Drift env**: bila env aplikasi terbaca, `backup.sh` membandingkan identitas target (`DATABASE_URL` host/port/db, `STORAGE_DIR`, `APP_ENV`) antara `backup.env` dan `env`; tidak cocok = gagal sebelum dump (`BACKUP_ALLOW_ENV_DRIFT=1` hanya untuk pengecualian disadari). File env bersifat otoritatif: variabel warisan shell operator dibersihkan sebelum parsing.
- Publish arsip/marker atomik + fsync direktori + chown ke user aplikasi; direktori kerja plaintext berada di bawah direktori backup (0700), dan verifikasi arsip bersifat streaming tanpa salinan plaintext kedua di disk. Ekstraksi arsip/storage dibatasi kuota (file/total) agar arsip korup/hostile tidak memenuhi disk sebelum verifikasi selesai.
- Sukses menulis `.last-backup-success` (dipakai monitor untuk alert backup basi) dan menghapus marker gagal; gagal menulis `.last-backup-failed` + webhook generik.

Catatan konsistensi: dump DB diambil sebelum tar storage, jadi baris di dump menunjuk file yang ada saat dump; file yang dihapus persis di tengah backup masih bisa balapan. Manifest hash di metadata membuat isi arsip selalu dapat dibuktikan persis.

### Kunci & konfigurasi

```bash
sudo sh -c 'umask 077 && openssl rand -base64 48 > /etc/inpartner-lms/backup.key'
sudo chown inpartner-lms:inpartner-lms /etc/inpartner-lms/backup.key
sudo chmod 0600 /etc/inpartner-lms/backup.key
sudo cp deploy/env/backup.env.example /etc/inpartner-lms/backup.env
sudo chown root:inpartner-lms /etc/inpartner-lms/backup.env
sudo chmod 0640 /etc/inpartner-lms/backup.env
```

Simpan salinan `backup.key` di password manager organisasi **di luar VPS**. Simpan juga `MFA_ENCRYPTION_KEY` dari `/etc/inpartner-lms/env` di sana bila diisi: kunci itu tidak ikut di arsip backup, dan tanpa kunci yang sama pengguna yang MFA-nya aktif tidak bisa login setelah server dipulihkan. Jangan menggantinya selama masih ada pengguna dengan MFA aktif.

### Kredensial offsite (pilih satu, di `backup.env`)

**rclone:** `OFFSITE_TOOL=rclone`, `OFFSITE_REMOTE=r2:inpartner-lms-backups/prod`, config di `RCLONE_CONFIG=/opt/inpartner-lms/.config/rclone/rclone.conf` (buat dengan `sudo -u inpartner-lms HOME=/opt/inpartner-lms rclone config`). `backup.sh` memvalidasi config terbaca dan remote ada **sebelum** dump.

**aws:** `OFFSITE_TOOL=aws`, `OFFSITE_REMOTE=s3://inpartner-lms-backups/prod`, `AWS_REGION=...`, dan kredensial salah satu dari: `AWS_ACCESS_KEY_ID`+`AWS_SECRET_ACCESS_KEY`(+`AWS_SESSION_TOKEN`) di `backup.env`, **atau** file `AWS_SHARED_CREDENTIALS_FILE=/opt/inpartner-lms/.aws/credentials` (+`AWS_PROFILE`). `AWS_ENDPOINT_URL` untuk R2/MinIO. Tanpa kredensial yang terbaca, backup gagal sebelum dump.

**Kebijakan fail-fast:** `OFFSITE_TOOL` wajib eksplisit (`rclone`/`aws`/`none`); `none` ditolak bila `BACKUP_REQUIRE_OFFSITE=1` atau `APP_ENV=production`; `rclone`/`aws` tanpa `OFFSITE_REMOTE`/kredensial ditolak sebelum dump.

Timer harian 02:15 WIB, apa pun timezone VPS-nya. Verifikasi manual pertama:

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
sudo -u inpartner-lms /opt/inpartner-lms/scripts/restore-drill.sh \
  --env-file /etc/inpartner-lms/backup.env --offsite
```

Drill memverifikasi: sidecar + AEAD + checksum dalam + metadata, manifest hash storage, `schema_version` scratch = metadata arsip, file material dan PDF sertifikat dari DB ada di storage hasil restore (PDF berawalan `%PDF`), skema scratch di-`migrate up` + `compat` terhadap binary, aplikasi boot di atas DB scratch dan `/healthz` dalam menjawab versi `drill`, serta login smoke (alur CSRF asli) bila `DRILL_LOGIN_*` diisi — bila tidak, dilaporkan `SKIPPED`, bukan lulus.

**Mode strict** (`--strict`, otomatis untuk `--offsite`): PASS wajib membuktikan semuanya — arsip offsite terbaru berumur ≤ `DRILL_MAX_AGE_HOURS` (default 48), boot lulus, login lulus, material dan PDF ada. Item `SKIPPED` adalah **kegagalan**, bukan lulus berbintang. Di server baru, siapkan dulu minimal satu lampiran materi dan satu sertifikat yang PDF-nya sudah terbit, lalu jalankan backup; tanpa keduanya drill `--offsite` pasti gagal. CI menjalankan drill `--strict` dengan baris material/sertifikat asli.

Mode lain: tanpa flag = backup lokal segar lalu restore (bukti jalur lokal); `--archive <file>` = arsip tertentu. Passphrase yang terkonfigurasi tapi tidak terbaca = **gagal** (tidak ada substitusi ephemeral diam-diam). Kunci ephemeral hanya dengan `--allow-ephemeral-key` di luar production (CI memakai `APP_ENV=test`) dan tidak pernah untuk `--offsite`/`--archive`. User DB butuh `CREATEDB` (§2).

### Restore insiden ke target nyata

Konfirmasi mengikat **host, port, database, dan path storage absolut**:

```bash
# Validasi dulu tanpa mengubah apa pun. DSN dibaca dari env file, TIDAK
# lewat argv (password di --database-url terlihat di ps/history; opsi itu
# tetap ada dengan peringatan keras, atau pakai INPARTNER_RESTORE_DATABASE_URL):
sudo /opt/inpartner-lms/scripts/restore.sh \
  --archive /var/backups/inpartner-lms/inpartner-lms-YYYYMMDDTHHMMSSZ.tar.enc \
  --passphrase-file /etc/inpartner-lms/backup.key \
  --env-file /etc/inpartner-lms/env \
  --migrate-env-file /etc/inpartner-lms/migrate.env \
  --confirm-target 127.0.0.1:5432/inpartner_lms \
  --confirm-storage /var/lib/inpartner-lms/storage \
  --dry-run
# --migrate-env-file wajib di production: restore membuat ulang tabel, dan
# inpartner_app di env aplikasi memang tidak punya hak itu.
# Restore sungguhan (script menghentikan aplikasi dan memverifikasi inactive):
sudo /opt/inpartner-lms/scripts/restore.sh \
  --archive /var/backups/inpartner-lms/inpartner-lms-YYYYMMDDTHHMMSSZ.tar.enc \
  --passphrase-file /etc/inpartner-lms/backup.key \
  --env-file /etc/inpartner-lms/env \
  --migrate-env-file /etc/inpartner-lms/migrate.env \
  --migrate-bin /opt/inpartner-lms/current/migrate \
  --confirm-target 127.0.0.1:5432/inpartner_lms \
  --confirm-storage /var/lib/inpartner-lms/storage
sudo systemctl start inpartner-lms.service
curl -fsS http://127.0.0.1:8080/healthz  # wajib status ok + schema/storage/write ok
```

Pengaman `restore.sh`: parameter query DSN yang bisa mengalihkan target ditolak (tidak dibuang diam-diam); sidecar `.sha256` **wajib**; ekstraksi tar aman (allowlist, tanpa symlink/hardlink/path-escape, kuota ukuran) ke staging `mktemp` dan manifest storage diverifikasi **sebelum** DB disentuh; backup pre-restore **terenkripsi AEAD** + sidecar diambil dulu (gagal = batal); `pg_restore --single-transaction --exit-on-error` (gagal = rollback transaksi, bukan setengah ter-restore); swap storage berupa rename setelah DB sukses. `--confirm` polos hanya untuk DB scratch `*_drill_*`/`*_test`, dan restore scratch ke path storage production tetap wajib `--confirm-storage`.

**Fail-closed & kompatibilitas:** tanpa systemd/unit tidak ditemukan, restore non-scratch **ditolak** (tidak bisa membuktikan aplikasi berhenti; `--allow-no-systemd` hanya bila aplikasi terbukti berhenti dengan cara lain). Target storage berupa symlink ditolak. Dengan `--migrate-bin`, preflight membandingkan `schema_version` arsip vs skema yang diharapkan binary (`migrate expected`): arsip lebih baru = ditolak sebelum target disentuh; arsip lebih lama di-`migrate up` sesudah restore lalu `migrate compat` wajib lulus sebelum aplikasi boleh start. **Ownership:** storage hasil restore di-chown rekursif ke user aplikasi dan dibuktikan bisa ditulis **sebagai user itu** (`runuser`/`sudo -u`); gagal = restore dinyatakan gagal, bukan sukses — restore sebagai root tidak lagi meninggalkan storage milik root yang membuat aplikasi tidak bisa menulis.

---

## 8. Deploy Rilis Baru & Rollback

Perubahan di branch `Production` bisa terpasang sendiri; lihat [deployment-otomatis.md](deployment-otomatis.md). Bagian ini menjelaskan cara manual.

### Deploy

```bash
sudo /opt/inpartner-lms/scripts/deploy-release.sh v1.0.1 ~/inpartner-release
```

Urutan (terserialisasi flock operasi): snapshot pra-deploy **penuh** → verifikasi metadata snapshot (`mode=full`, `has_storage=true`, sidecar) → verifikasi stamp artifact = versi tujuan → instal rilis via direktori temp + rename (rilis immutable) → **stop aplikasi dan verifikasi inactive** → `migrate up` (timeout 30 menit, `MIGRATE_TIMEOUT_SECONDS`) → skema sesudah wajib persis `EXPECTED_SCHEMA` artifact → switch symlink → start → health check dalam yang **wajib melaporkan `version=v1.0.1`** (binary lama yang masih menjawab = gagal). Migration tidak pernah berjalan saat binary lama melayani traffic. Bila `migrate up` gagal, rilis lama di-start ulang utuh. Bila health check gagal, tidak ada auto-rollback (terutama skema tidak pernah di-rollback otomatis); pesan error menyebut versi sebelumnya, versi skema sebelum/sesudah, dan perintah rollback manual yang persis.

**Retry deploy:** `deploy-release.sh v1.0.1 <artifact> --retry` melanjutkan deploy versi yang sama sesudah kegagalan (health check/crash di tengah): direktori rilis yang sudah ada dipakai ulang hanya bila keempat binary **byte-identical** dengan artifact; berbeda = ditolak (naikkan versi). Tanpa `--retry`, deploy ulang versi yang sedang berjalan tetap ditolak.

### Rollback aplikasi

Target **eksplisit wajib**; rollback ke versi yang sedang berjalan ditolak, sehingga menjalankan perintah yang sama dua kali tidak pernah mengulang penurunan skema:

```bash
sudo /opt/inpartner-lms/scripts/rollback.sh v1.0.0
```

Urutan: **preflight kompatibilitas** → stop → switch symlink → start → health check dalam versi target. Preflight membaca skema yang diharapkan binary target (`migrate expected`): rollback aplikasi-saja melintasi perubahan skema **ditolak sebelum apa pun dihentikan** (binary lama tidak akan bisa melayani skema baru dengan benar), lengkap dengan perintah `--migrate-down` yang benar. Binary lama tanpa `expected` wajib ack eksplisit `--ack-schema-compat <target>:<skema-hidup>`. `.previous_release` diperbarui ke versi asal rollback. Tanpa `--migrate-down`, skema tidak disentuh.

### Rollback skema (hanya bila memang perlu)

```bash
# Token ack mengikat backup yang terverifikasi: <target>:<from>-><to>:<sha256[0:12]>
# (script mencetak token persisnya di preflight bila belum cocok)
# Pakai backup penuh BARU yang dibuat sesudah deploy: snapshot pra-deploy masih
# berisi skema lama, jadi ditolak.
sudo /opt/inpartner-lms/scripts/rollback.sh v1.0.0 --migrate-down \
  --schema-from 11 --schema-to 10 \
  --confirm-schema-rollback 'v1.0.0:11->10:0123abcd4567' \
  --backup-file /var/backups/inpartner-lms/pre-deploy/inpartner-lms-YYYYMMDDTHHMMSSZ.tar.enc
```

Syarat semuanya: `--schema-from` cocok dengan versi skema **hidup** (`migrate version`) dan `--schema-to` persis skema yang diharapkan binary target, token ack persis `<target>:<from>-><to>:<sha12 backup>`, dan backup **terverifikasi penuh** — bukan hanya sidecar: dekripsi AEAD + checksum dalam + metadata `mode=full`, `has_storage=true`, `schema_version` = `--schema-from`, umur ≤ `ROLLBACK_BACKUP_MAX_AGE_HOURS` (default 168 jam). Urutan: stop aplikasi → `migrate down-to 9` memakai binary rilis **saat ini** → switch symlink → start → health versi. Rollback skema ke `0` ditolak (down `00001` menghapus 23 tabel; restore backup adalah jalurnya). Di sisi Go, `migrate down`/`down-to` production ditolak tanpa token `ALLOW_PRODUCTION_MIGRATE_DOWN` yang hanya diset `rollback.sh` setelah guard di atas.

**Kebenaran down migration per versi** (jangan berasumsi reversibel):

| Down | Akibat |
|---|---|
| `00014` | Menghapus tabel `user_mfa`, `user_mfa_recovery_codes`, dan `mfa_challenges` (konfigurasi MFA TOTP & kode pemulihan seluruh user terhapus). |
| `00013` | Index performa tambahan; reversibel penuh. |
| `00012` | Menghapus kolom `avatar_storage_key` pada tabel `users` (metadata referensi foto profil hilang; file avatar di storage perlu dibersihkan manual bila ingin dihapus). |
| `00011` | Membuang constraint hash v2 + trigger no-truncate audit (rantai kembali format lama; verifikasi `migrate verify-audit` sesudahnya). |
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

`inpartner-lms-monitor.timer` menjalankan `monitor.sh` tiap 15 menit: service aktif + deteksi crash-loop (delta `NRestarts`), **`/healthz` dalam** (`MONITOR_HEALTH_URL`, default loopback; kosong menonaktifkan), disk `MONITOR_DISK_PATHS` di bawah `MONITOR_DISK_MAX_PCT`, masa berlaku sertifikat TLS minimal `MONITOR_TLS_MIN_DAYS`, dan kesegaran backup (`.last-backup-success` lebih muda dari `BACKUP_MAX_AGE_HOURS`, tanpa marker gagal). Webhook **ter-dedup per check**: kegagalan berulang hanya mengalert sekali lalu maksimal tiap `MONITOR_ALERT_REPEAT_HOURS` (default 6), plus satu notifikasi **recovery** saat check lulus lagi. `MONITOR_DEADMAN_URL` (opsional) di-ping hanya pada run yang sepenuhnya sehat — layanan eksternal mengalert saat ping berhenti, satu-satunya mode gagal (host/monitor mati) yang tidak bisa dilaporkan monitor lokal sendiri. Kegagalan = log journal keras + exit nonzero (memicu `OnFailure` alert). Unit oneshot punya `TimeoutStartSec` (backup 4 jam, monitor 5 menit, alert 2 menit) dan path cache sandbox eksplisit (`XDG_CACHE_HOME`/`AWS_CLI_CACHE_DIR` di bawah `/opt/inpartner-lms/.cache`). File sertifikat TLS harus terbaca user `inpartner-lms` (direktori `archive/` certbot biasanya 0700 root — beri ACL baca pada `fullchain.pem` atau arahkan `MONITOR_TLS_CERT_FILE` ke salinan terbaca); bila tidak terbaca monitor mengalert `tls_missing`, bukan diam. RPO saat ini ±24 jam (backup harian); naikkan frekuensi timer backup bila organisasi butuh RPO lebih kecil.

- [ ] `APP_ENV=production`, `APP_BASE_URL=https://...`, `API_DOCS_ENABLED=false` di `/etc/inpartner-lms/env` (0640); variabel offsite/alert hanya di `backup.env`.
- [ ] Kredensial Super Admin awal diganti, `SEED_ADMIN_PASSWORD` dihapus dari env.
- [ ] HTTPS + `certbot renew --dry-run` sukses, `nginx -t` bersih, stapling terverifikasi.
- [ ] Timer backup + monitor aktif; upload offsite terverifikasi dari remote; `OFFSITE_TOOL` eksplisit, `BACKUP_REQUIRE_OFFSITE=1`.
- [ ] `ALERT_WEBHOOK_URL` terisi di `backup.env` (atau keputusan journal-only disadari).
- [ ] `backup.key` dan `MFA_ENCRYPTION_KEY` (bila diisi) tersimpan di luar VPS.
- [ ] Migration `00003`–`00014` diterapkan sebelum binary baru melayani traffic; `migrate version` tercatat; script + unit + binary `ops` terbaru terpasang.
- [ ] `restore-drill.sh --offsite` lulus di VPS target termasuk boot (dan login bila `DRILL_LOGIN_*` diisi) — gate ADR-002 (stempel otomatis `.last-offsite-drill-success`).
- [ ] Jalankan verifikasi gerbang Go-Live otomatis di VPS target sebelum mengizinkan trafik penuh:
  `sudo /opt/inpartner-lms/scripts/verify-golive.sh` (atau tambahkan `--run-drill` bila `restore-drill.sh --offsite` belum dijalankan; menguji env/permission, penghapusan `SEED_ADMIN_PASSWORD`, `systemd`, `migrate compat` + `verify-audit`, `/healthz` lewat loopback dan terblokir dari alamat publik, TLS sertifikat live + header keamanan HTTPS, `/api/v1/health` 200, `/api/docs` & file sensitif 404, serta stempel restore-drill offsite). HSTS yang tidak dikirim hanya menjadi peringatan bila `APP_BASE_URL` memakai port sendiri di host bersama.
- [ ] UAT lokal semua role + smoke test HTTPS publik setelah deploy (termasuk `/healthz`, login, MFA `/profile/mfa` bila `MFA_ENCRYPTION_KEY` diisi, katalog, `/api/v1/health`, dan `/api/docs` 404 di production).
- [ ] Pengguna diberi tahu kemungkinan logout sekali bila ini deploy pertama dengan cookie `__Host-`.

Pemantauan harian:

```bash
sudo journalctl -u inpartner-lms -f
sudo systemctl list-timers 'inpartner-lms-*'
sudo journalctl -u inpartner-lms-backup -u inpartner-lms-monitor -n 50 --no-pager
df -h /var/lib/inpartner-lms /var/backups/inpartner-lms
```

**Metrik di log (#25):** setiap 5 menit aplikasi menulis empat baris metrik ke journal. Tidak ada endpoint metrik, jadi tidak ada yang terbuka ke publik. Detail laporan uji beban & analisis `pg_trgm` tersedia di [docs/loadtest-report.md](loadtest-report.md).

```bash
sudo journalctl -u inpartner-lms --since "1 hour ago" -o cat | grep metrics
```

| Baris log | Yang perlu diperhatikan |
| :--- | :--- |
| `http request metrics` | `p95_ms`, `p99_ms`, `max_ms` untuk memantau degradasi endpoint (mengecualikan `/healthz`), serta `status_429` dan `status_5xx` untuk deteksi lonjakan rate-limit atau error server. |
| `database lock metrics` | `waiting_locks` / `waiting_advisory` > 0 berkepanjangan atau `longest_tx_seconds` naik menandakan antrean lock atau transaksi terbuka terlalu lama. |
| `database pool metrics` | `in_use` sering sama dengan `max`, atau `waits` dan `wait_ms` terus naik: permintaan menunggu koneksi, lihat penyesuaian `DB_MAX_CONNS` di §4. `canceled` di atas 0: ada permintaan yang batal saat menunggu koneksi. |
| `certificate pdf queue metrics` | `due` atau `oldest_due_seconds` terus naik: pembuatan PDF tertinggal. `exhausted` di atas 0: ada PDF yang gagal 5 kali dan harus dicoba ulang dari halaman admin Sertifikat. |

`acquires`, `waits`, `wait_ms`, dan `canceled` adalah jumlah selama 5 menit terakhir, bukan total sejak aplikasi menyala.

---

## 10. Parser Env Aman & Test Operasi

Semua script operasi membaca file env lewat `deploy/scripts/env-lib.sh` (`load_env_file <file> [VAR...]`), **bukan** `source`: isi file tidak pernah dieksekusi, baris malformed ditolak dengan nomor baris, dan hanya variabel allowlist/dikenal (termasuk `API_DOCS_ENABLED`, `SESSION_IDLE_TIMEOUT_MINUTES`, kredensial AWS/rclone, `MONITOR_*`) yang di-export — `PATH=`/`LD_PRELOAD=` liar tidak bisa membajak script. Helper bersama di file yang sama menjamin secret tidak masuk argv (PG* env, curl stdin config, passphrase file), lock `flock`, verifikasi sidecar wajib, dan health check identitas versi. Instal semua `deploy/scripts/*.sh` bersama-sama agar `env-lib.sh` selalu ada di sebelah pemanggilnya.

Test mandiri tanpa root/network/database (stub pg/curl/systemctl/rclone/aws; binary `ops` asli dibangun dari Go):

```bash
bash deploy/scripts/ops_guard_test.sh
```

---

## 11. Kebijakan Retensi & Arsip `audit_logs`

Tabel `audit_logs` bersifat **append-only** (dijaga trigger PostgreSQL + role `inpartner_app` tanpa hak `UPDATE`/`DELETE`/`TRUNCATE`) dan memakai hash chain v2 (`migrate verify-audit`).

- **Mitigasi lonjakan tulis:** event `auth.login_failed` (`unknown_email` per IP, `bad_password` per IP+user) dideduplikasi maksimal 1 baris per menit ke `audit_logs`, sementara setiap percobaan gagal tetap tercatat lengkap di log terstruktur `slog`.
- **Retensi aktif:** simpan minimal **12–24 bulan** data terbaru di tabel utama `audit_logs` untuk audit operasional dan penelusuran insiden.
- **Arsip tahunan aman (tanpa memutus hash chain v2):**
  1. Verifikasi integritas rantai saat ini dengan `migrate verify-audit`.
  2. Ekspor rentang periode yang akan diarsipkan (beserta baris terakhir `prev_hash` dan `row_hash` sebagai titik jangkar / *checkpoint*) ke berkas terenkripsi AEAD (`ops`) dan unggah ke storage offsite ber-retensi.
  3. Catat hash `entry_hash` penutup periode arsip di runbook/sistem eksternal yang tidak dapat diubah oleh aplikasi. Untuk anchor berkala harian/mingguan, jalankan `migrate audit-checkpoint` (output JSON `{id, entry_hash, hash_version, created_at, exported_at}`) lalu kirim hasilnya ke penyimpanan append-only di luar VPS.
  4. Penghapusan baris lama dari database **tidak** dilakukan otomatis oleh aplikasi dan hanya boleh dijalankan lewat prosedur maintenance manual menggunakan role `inpartner_migrate` setelah arsip terverifikasi dapat di-restore.
