# Arsitektur Aplikasi — INPARTNER LMS

Dokumen ini mendefinisikan struktur repositori, batas tanggung jawab modul, aturan dependensi (*Dependency DAG*), arsitektur keamanan, pola antarmuka HTMX/Templ, dan blueprint operasional production untuk **INPARTNER LMS**.

---

## 1. Gaya Arsitektur & Prinsip Desain

INPARTNER LMS dibangun sebagai **Modular Monolith** dengan server-side rendering (SSR):

- **Satu Binary Go (`cmd/server`)**: Seluruh modul bisnis dikompilasi ke dalam satu proses yang ringan, berkomunikasi langsung melalui pemanggilan method Go di dalam memori dan berbagi transaksi PostgreSQL (`pgx.Tx`) bila dibutuhkan atomisitas lintas-modul.
- **Tanpa Layer Berlebihan**: Setiap modul bisnis berisi file yang jelas sesuai kebutuhan (`store.go` / `service.go` / `handler.go` / `model.go` / `templates.templ`), tanpa memaksakan interface repository generik di mana tidak ada kebutuhan *polymorphism* atau *mocking* lintas batas.
- **Kepatuhan Template**: File `.templ` hanya menerima ViewModel yang sudah disiapkan handler/service; dilarang melakukan query database atau logika bisnis di dalam template.

---

## 2. Struktur Repositori Target

```text
inp3/
├── cmd/
│   ├── server/                   # Entrypoint HTTP server, wiring DI, graceful shutdown
│   ├── migrate/                  # CLI Goose (up/down/down-to/status/version, guard production)
│   ├── seed/                     # CLI idempoten akun awal (super admin dst.)
│   └── ops/                      # Helper arsip backup AEAD untuk script operasi
├── internal/
│   ├── config/                   # Parsing & validasi environment variable
│   ├── database/                 # Setup pgxpool, helper transaksi, runner Goose
│   ├── storage/                  # Manajemen file lokal non-publik (materi & PDF sertifikat)
│   ├── web/                      # Middleware (auth, RBAC, CSRF, rate limit, slog),
│   │                             #   helper HTMX, flash message, base layout Templ
│   ├── auth/                     # Login, logout, session DB, Argon2id, ganti password
│   ├── user/                     # Manajemen akun internal & eksternal, profil
│   ├── role/                     # Definisi role & assignment user_roles
│   ├── registration/             # Registrasi eksternal & alur approval admin
│   ├── course/                   # Course, kebijakan kelulusan, penugasan instruktur
│   ├── module/                   # Modul course & pengurutan
│   ├── lesson/                   # Materi teks, video embed, lampiran file
│   ├── schedule/                 # Jadwal pelatihan & pencatatan absensi
│   ├── enrollment/               # Pendaftaran peserta ke course & validasi akses
│   ├── assessment/               # Kuis, bank soal, attempt berbatas waktu, penilaian server
│   ├── progress/                 # Progres pelajaran & evaluasi syarat kelulusan
│   ├── certificate/              # Penerbitan otomatis, render PDF/QR, verifikasi publik, pencabutan
│   ├── report/                   # Metrik dashboard admin, laporan, ekspor CSV
│   ├── api/                      # API JSON internal read-only /api/v1 + OpenAPI (ADR-011)
│   ├── opsarchive/               # Format arsip backup AEAD + ekstraksi tar aman
│   ├── buildinfo/                # Identitas versi rilis untuk /healthz
│   ├── testdb/                   # Guard TEST_DATABASE_URL berakhiran _test
│   ├── validate/                 # Helper validasi bersama
│   └── audit/                    # Penulisan & peninjauan audit_logs (append-only)
├── migrations/                   # File migrasi SQL Goose (Up & Down)
├── web/
│   ├── static/                   # htmx.min.js (vendored), app.css (hasil build), logo/aset
│   └── styles/
│       └── input.css             # Sumber Tailwind CSS & konfigurasi daisyUI
├── docs/
│   ├── decisions.md              # ADR & aturan bisnis yang disepakati
│   ├── architecture.md           # Dokumen ini
│   ├── erd.md                    # ERD final & spesifikasi tabel/indeks (24 tabel)
│   ├── transactions.md           # Alur transaksi & strategi locking
│   └── deployment.md             # Runbook production: deploy/backup/restore/rollback/monitor
├── deploy/
│   ├── nginx/                    # Konfigurasi reverse proxy & header keamanan TLS
│   ├── systemd/                  # Unit file inpartner-lms.service
│   └── scripts/                  # Skrip backup offsite, restore drill, & rollback
├── docker-compose.yml            # PostgreSQL lokal untuk development
├── Makefile                      # Target dev, templ, css, migrate, test, build
├── .env.example                  # Contoh konfigurasi environment (tanpa secret)
└── go.mod
```

---

## 3. Batas Modul & Tanggung Jawab

### Paket Infrastruktur (Layer 0)

| Paket | Tanggung Jawab |
|---|---|
| `internal/config` | Memuat env (`APP_ENV`, `APP_ADDR`, `APP_BASE_URL`, `APP_TIMEZONE`, `DATABASE_URL`, `SESSION_COOKIE_NAME`/`SESSION_TTL_HOURS`/`SESSION_IDLE_TIMEOUT_MINUTES`, `STORAGE_DIR`, `TRUSTED_PROXIES`, `API_DOCS_ENABLED`, `LOG_LEVEL`) dengan fail-fast saat startup bila konfigurasi wajib kosong/tidak valid; di production nama cookie sesi otomatis berprefix `__Host-`. |
| `internal/database` | Inisialisasi `pgxpool.Pool`, helper `WithTx(ctx, pool, fn)` untuk menjalankan operasi dalam `pgx.Tx` dengan rollback otomatis saat panic/error, serta helper error PostgreSQL (deteksi `23505` unique violation, `23503` FK violation). |
| `internal/storage` | Abstraksi penyimpanan disk lokal di luar webroot (`Save`, `Open`, `Delete`) dengan sanitasi path, validasi ukuran, validasi *magic bytes*, dan generasi `storage_key` acak. |
| `internal/imaging` | Helper gambar bersama untuk thumbnail, materi, dan avatar: membaca orientasi EXIF dan menerapkannya ke piksel sebelum re-encode membuang metadata. |
| `internal/audit` | Pencatat `audit_logs` berantai hash di dalam/luar transaksi (`Write`) serta query daftar audit log berpaginasi/filter untuk admin; append-only ditegakkan trigger DB (UPDATE kecuali nullifikasi aktor via FK, DELETE selalu ditolak). |
| `internal/web` | Chi middleware (Request ID, structured `slog`, recoverer, security headers, CSRF, rate limiter, session loader, RBAC guard, `must_change_password` guard), renderer Templ, helper HTMX (`HX-Redirect`, `HX-Trigger`, deteksi `HX-Request`). |

### Modul Bisnis (`internal/` — 14 Modul Sesuai PRD + API Internal)

| Modul | Tanggung Jawab |
|---|---|
| `role` | Membaca master `roles`, menetapkan/mencabut `user_roles`, dan helper pengecekan izin RBAC. |
| `user` | CRUD pengguna internal, melihat/mengelola status pengguna (`active`, `inactive`, `suspended`), profil pengguna sendiri, serta daftar filter/paginasi pengguna. |
| `auth` | Verifikasi kredensial (Argon2id + concurrency semaphore), pembuatan/penghapusan session di `sessions`, penggantian password wajib/sukarela, pencabutan seluruh session aktif user saat suspend/ganti password. |
| `registration` | Form & validasi registrasi eksternal, pembuatan akun `inactive` + `registration_requests` `pending` (termasuk daftar ulang untuk mantan `rejected`), dan transaksi `approve` / `reject` oleh admin. |
| `course` | Katalog publik & internal, CRUD course, pengaturan visibilitas (`audience`), mode pendaftaran (`enrollment_mode`), kebijakan kelulusan, dan assignment `course_instructors`. |
| `module` | CRUD `course_modules` dan pengelolaan urutan modul di dalam course. |
| `lesson` | CRUD `lessons` (artikel, embed video, dokumen, campuran) serta unggah/unduh terotorisasi `lesson_materials`. |
| `schedule` | CRUD `training_schedules` dan pencatatan `schedule_attendances` oleh Instructor/Admin. |
| `enrollment` | Pendaftaran peserta oleh admin atau self-enrollment, validasi kelayakan (`audience`, status `published`, kapasitas jadwal), pencegahan duplikasi, serta helper `CanAccessCourse` bagi peserta/instruktur/admin. |
| `progress` | Pencatatan `lesson_progress` per enrollment, penghitungan persentase progres materi, dan pengecekan apakah seluruh syarat kelulusan course telah terpenuhi. |
| `assessment` | CRUD `assessments`, `questions`, `question_options`; memulai `assessment_attempts` dengan batas waktu & `max_attempts`; menerima jawaban, menghitung skor di server, serta menampilkan hasil tanpa membocorkan kunci sebelum submit. |
| `certificate` | Penerbitan sertifikat otomatis secara idempoten (di dalam transaksi saat syarat terpenuhi), penomoran `certificate_sequences`, render PDF + QR code di luar transaksi, mekanisme retry `pdf_status = 'failed'`, halaman verifikasi publik `/verify/{token}`, dan pencabutan sertifikat. |
| `report` | Query analitik baca-saja untuk dashboard admin (ringkasan user, enrollment, tingkat penyelesaian, kelulusan kuis, sertifikat terbit) dan ekspor CSV yang aman dari *CSV formula injection*. |
| `api` | API JSON **internal read-only** `/api/v1` (ADR-011): DTO tanpa email/token/hash, session cookie web, audience `internal_only` ditegakkan, link meeting hanya untuk enrolled/admin, kontrak error selalu JSON; OpenAPI di `internal/api/openapi.yaml`, docs interaktif `/api/docs` khusus admin dan nonaktif default di production. Route API terpisah dari middleware web (tanpa redirect HTML/CSRF form), dengan rate limit + `Retry-After` sendiri. |

---

## 4. Aturan Dependensi Satu Arah (Anti Import-Cycle DAG)

Go melarang *circular imports*. Oleh karena itu, dependensi antar paket di dalam `internal/` wajib mengikuti graf satu arah (*Directed Acyclic Graph*):

```mermaid
flowchart TD
    config["config"]
    database["database"]
    storage["storage"]
    audit["audit"]
    web["web"]

    role["role"]
    user["user"]
    auth["auth"]
    registration["registration"]

    course["course"]
    module["module"]
    lesson["lesson"]
    schedule["schedule"]

    enrollment["enrollment"]
    progress["progress"]
    assessment["assessment"]
    certificate["certificate"]
    report["report"]

    database --> config
    audit --> database
    web --> config

    role --> database
    role --> audit
    user --> database
    user --> role
    user --> audit
    auth --> database
    auth --> user
    auth --> audit
    registration --> database
    registration --> user
    registration --> role
    registration --> audit

    course --> database
    course --> user
    course --> audit
    module --> database
    module --> course
    module --> audit
    lesson --> database
    lesson --> module
    lesson --> course
    lesson --> storage
    lesson --> audit
    schedule --> database
    schedule --> course
    schedule --> audit

    enrollment --> database
    enrollment --> user
    enrollment --> course
    enrollment --> schedule
    enrollment --> audit

    progress --> database
    progress --> enrollment
    progress --> lesson
    progress --> schedule
    progress --> course

    assessment --> database
    assessment --> enrollment
    assessment --> course
    assessment --> module
    assessment --> audit

    certificate --> database
    certificate --> enrollment
    certificate --> course
    certificate --> progress
    certificate --> assessment
    certificate --> storage
    certificate --> audit

    report --> database
    report --> course
```

### Aturan Penjagaan Batas
1. **Paket lapisan bawah tidak boleh mengimpor paket lapisan atas.** Contoh: `progress` dan `assessment` **tidak boleh** mengimpor `certificate`.
2. **Orkestrasi lintas-batas via hook kecil:** Ketika peserta menyelesaikan pelajaran (di modul `progress`) atau lulus assessment (di modul `assessment`), modul tersebut memanggil interface kecil yang didefinisikan oleh dirinya sendiri, misalnya:
   ```go
   type CompletionEvaluator interface {
       TryIssueOnCompletion(ctx context.Context, enrollmentID int64) error
   }
   ```
   Implementasi konkret dari `certificate.Service` disuntikkan melalui `cmd/server/main.go`.
3. **Router & Handler:** Setiap modul bisnis mendaftarkan route-nya sendiri (`RegisterRoutes(r chi.Router, mw ...)`), sementara `internal/web` menyediakan middleware otentikasi, RBAC, CSRF, dan layout dasar tanpa mengimpor modul bisnis mana pun (menggunakan tipe `SessionPrincipal` minimal).

---

## 5. Arsitektur Keamanan & Mitigasi OWASP Top 10

| Risiko OWASP / Ancaman | Kontrol yang Diterapkan Sejak Awal |
|---|---|
| **A01: Broken Access Control / IDOR** | Setiap route terproteksi melewati middleware RBAC (`RequireRole(...)`). Resource-level guard memverifikasi: (a) peserta hanya boleh mengakses course jika memiliki enrollment aktif (`user_id = principal.ID`), (b) instruktur hanya boleh mengelola course yang terdaftar di `course_instructors`, (c) attempt assessment & progres milik `enrollment.user_id == principal.ID`, (d) unduh materi & PDF melewati pengecekan otorisasi server sebelum file dikirim. |
| **A02: Cryptographic Failures** | Password di-hash menggunakan **Argon2id** (`m=64MB`, `t=2`, `p=2`, salt 16 byte, key 32 byte). Token session & token verifikasi sertifikat menggunakan `crypto/rand` minimal 32 byte. Cookie session ditandai `HttpOnly`, `SameSite=Lax`, `Secure` + prefix `__Host-` di production, dengan idle timeout dan rotasi sesi; di DB hanya tersimpan hash SHA-256 token session **dan** token verifikasi sertifikat (migration `00008`). Backup terenkripsi AES-256-GCM AEAD via binary `ops`. |
| **A03: Injection (SQL, XSS, CSV)** | Seluruh query menggunakan *parameterized SQL* melalui `pgx` (tanpa string concatenation untuk nilai user). Templ melakukan auto-escaping kontekstual terhadap seluruh nilai HTML. Konten `body_markdown` pelajaran dirender melalui *zero-dependency* Markdown renderer (`internal/web/markdown.go`) yang melakukan escaping HTML ketat dan hanya mengizinkan tautan `http://`/`https://`. Ekspor CSV mengawali sel yang diawali `=`, `+`, `-`, `@`, tab, atau CR dengan tanda kutip tunggal (`'`) untuk mencegah *CSV Formula Injection*. |
| **A04: Insecure Design (Business Logic)** | Evaluasi skor kuis 100% di server; kunci jawaban (`is_correct`) tidak pernah dimasukkan ke DTO peserta sebelum selesai. Waktu kadaluarsa attempt (`expires_at`), batas `max_attempts`, pencegahan duplikasi enrollment, dan penerbitan sertifikat dijaga oleh constraint DB + row-level lock (`FOR UPDATE`). |
| **A05: Security Misconfiguration** | Secret tidak disimpan di Git (`.env` di-gitignore). Nginx menambahkan header `Strict-Transport-Security`, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: strict-origin-when-cross-origin`, dan `Content-Security-Policy` ketat (`script-src 'self'` karena HTMX & CSS dilayani secara lokal tanpa CDN eksternal). Error detail internal hanya dicatat ke `slog`, tidak ditampilkan ke browser. |
| **A07: Authentication Failures & DoS Argon2id** | Rate limiting login gagal (sliding window in-memory): 5 per 5 menit per IP+email, ditambah batas longgar 120 per 5 menit per IP agar satu kantor/kelas di balik satu IP publik tidak saling mengunci; IPv6 dihitung per /64. Batas Nginx hanya penahan banjir kasar. Memakai IP klien terverifikasi melalui `TrustedRealIP` (`TRUSTED_PROXIES`, default `127.0.0.1,::1`) agar header `X-Real-IP`/`X-Forwarded-For` hanya dipercaya dari reverse proxy resmi, dipadukan dengan **semaphore konkurensi Argon2id** (maksimal 4 verifikasi paralel) agar lonjakan percobaan login tidak memicu OOM pada VPS 4 GB RAM. Perubahan password, penangguhan akun (`suspended`), atau logout langsung mencabut session di DB. Akun baru internal / hasil reset admin dipaksa mengganti password (`must_change_password = TRUE`). |
| **A08: CSRF & Software Integrity** | Perlindungan CSRF berlapis: `http.CrossOriginProtection` (pemeriksaan Fetch Metadata `Sec-Fetch-Site` / `Origin`) dipadukan dengan token sinkronisasi per-session yang disisipkan ke form tersembunyi serta header global HTMX (`hx-headers`) pada elemen `<body>`. |
| **Unrestricted File Upload** | Validasi ekstensi allowlist (`pdf`, `docx`, `pptx`, `xlsx`, `png`, `jpg`, `webp`), verifikasi *magic bytes* serta struktur entry ZIP OOXML (`[Content_Types].xml` dan root entry dokumen) untuk `.docx`/`.pptx`/`.xlsx`; makro/ActiveX/objek OLE dan konten eksternal yang dimuat otomatis ditolak, sedangkan hyperlink biasa dan data grafik `.xlsx` tertanam diizinkan; PDF dengan skrip/lampiran ditolak (termasuk di dalam object stream terkompresi; PDF terproteksi yang tidak dapat diperiksa juga ditolak), `/OpenAction` hanya boleh memilih halaman awal, batas ukuran (default `10 MB` dari `system_settings` + `http.MaxBytesReader`), nama file fisik berupa UUID acak di direktori non-publik, serta `Content-Disposition: attachment` saat diunduh. |
| **A09: Security Logging & Monitoring** | Seluruh peristiwa sensitif (login gagal/berhasil, approval/reject registrasi, pembuatan/suspend user, perubahan role, enrollment, pencabutan sertifikat, perubahan `system_settings`) dicatat secara terstruktur ke `slog` (STDOUT/journald) dan `audit_logs` di database. |

---

## 6. Arsitektur Antarmuka (Templ + HTMX + Tailwind/daisyUI)

- **Bahasa UI:** Seluruh label, navigasi, pesan validasi, status badge, dan teks sertifikat menggunakan **Bahasa Indonesia** yang konsisten.
- **Konvensi HTMX:**
  - Pencarian, filter, paginasi tabel, dan aksi perubahan status menggunakan `hx-get` / `hx-post` dengan target container tabel/fragmen (mis. `#table-container`) sehingga halaman tidak reload penuh.
  - Aksi destruktif (suspend user, tolak registrasi, hapus modul/soal, cabut sertifikat) wajib menampilkan konfirmasi eksplisit (modal konfirmasi atau `hx-confirm` Bahasa Indonesia yang jelas) serta menyertakan token CSRF.
  - Navigasi halaman penuh menggunakan `hx-boost` secara selektif hanya jika aman terhadap state layout/CSRF, atau navigasi MPA standar yang cepat untuk transisi antar-portal (Public / Learner / Instructor / Admin).
- **Aset Lokal:** `htmx.min.js` disimpan di `web/static/js/htmx.min.js`; Tailwind CSS + daisyUI dikompilasi saat build ke `web/static/css/app.css` dan di-embed ke binary Go (`//go:embed`), disajikan dengan URL berversi hash `immutable` + ETag dan gzip (middleware Go maupun Nginx). Thumbnail katalog PNG/JPG memiliki varian resize 400/800/1200w; WebP dibatasi anggaran upload (512 KB/1600px) dan disajikan apa adanya.
- **HTMX History:** Request `HX-History-Restore-Request` selalu menerima halaman penuh, bukan fragmen; pencarian katalog memakai `hx-replace-url`, filter memakai `hx-push-url`, dan infinite scroll memakai cursor keyset snapshot.

---

## 7. Blueprint Operasional Production (Single VPS ≤ IDR 150.000/bulan)

- **Topologi VPS:** `1x Ubuntu LTS (2 vCPU, 4 GB RAM, 30–40 GB SSD/NVMe)`.
  - Nginx mendengarkan `:80` (redirect ke HTTPS) dan `:443` (Let's Encrypt TLS), meneruskan request ke Go binary di `127.0.0.1:8080`.
  - PostgreSQL native mendengarkan `127.0.0.1:5432` saja (tidak dibuka ke publik).
  - `inpartner-lms.service` (systemd) menjalankan binary `/opt/inpartner-lms/bin/server` sebagai user non-root `inpartner-lms` dengan `Restart=on-failure`, membaca `/etc/inpartner-lms/env` (`chmod 600`).
- **Migrasi & Rollback:** Runbook lengkap di [deployment.md](deployment.md). Deploy terserialisasi flock: snapshot pra-deploy penuh terverifikasi → stop aplikasi → `migrate up` (saat ini sampai `00013`) → switch symlink rilis berversi (4 binary: `server`, `migrate`, `seed`, `ops`) → health check wajib melaporkan versi target. Rollback aplikasi ke target eksplisit; rollback skema hanya dengan `--schema-from/--schema-to` + token konfirmasi + backup terverifikasi, dan kebenaran down per versi terdokumentasi (`00008` ireversibel untuk token verifikasi lama).
- **Backup & Restore:** Timer harian membuat arsip AES-256-GCM AEAD (DB + storage, manifest hash, sidecar wajib, rename atomik, verifikasi dekripsi) lalu upload offsite terverifikasi balik + retensi. Restore mengikat host/port/database/path storage, memakai `pg_restore --single-transaction`, dan didahului backup pre-restore terenkripsi. Gate ADR-002 tetap: `restore-drill.sh --offsite` dengan arsip/passphrase/kredensial production asli **wajib lulus di VPS target** sebelum dinyatakan siap production; drill lokal/CI tidak memenuhinya.
- **CI:** GitHub Actions (action dipin per SHA, Dependabot gomod/npm/github-actions) menjalankan gofmt-check, vet, staticcheck, govulncheck, shellcheck, npm audit, build Linux, suite test `-race` + PostgreSQL 16, dan restore drill ephemeral.
