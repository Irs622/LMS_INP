# INPARTNER LMS

Sistem Manajemen Pembelajaran (*Learning Management System*) untuk **PT Inpartner Optima Integra**, dibangun menggunakan arsitektur **Modular Monolith** dengan server-side rendering yang ringan, aman, dan efisien untuk operasional pada single VPS.

## Stack Teknologi

- **Backend:** Go, Chi Router, pgx (`pgxpool`), Goose (SQL migrations)
- **Frontend:** Templ, HTMX (aset statis lokal), Tailwind CSS v4 + daisyUI v5 (kompilasi build-time)
- **Database:** PostgreSQL 16
- **Keamanan:** Argon2id (*bounded concurrency*), session berbasis PostgreSQL (`HttpOnly`, `SameSite=Lax`, `Secure` di production), proteksi CSRF berlapis (`CrossOriginProtection` + synchronizer token), *login rate limiting*, RBAC backend, validasi upload berbasis *magic bytes*, dan `audit_logs`

## Dokumentasi Arsitektur & Desain

- [PRD.md](PRD.md) — Product Requirements Document
- [docs/decisions.md](docs/decisions.md) — Architecture & Product Decision Records (ADR)
- [docs/architecture.md](docs/architecture.md) — Struktur modul, DAG dependensi, kontrol OWASP Top 10, & blueprint VPS
- [docs/erd.md](docs/erd.md) — Entity Relationship Diagram & spesifikasi skema database (24 tabel)
- [docs/transactions.md](docs/transactions.md) — Alur transaksi kritis & strategi *row locking*
- [docs/deployment.md](docs/deployment.md) — Panduan deployment production, backup terenkripsi, uji restore, & rollback
- [docs/deployment-cpanel.md](docs/deployment-cpanel.md) — Penyesuaian untuk server yang sudah memakai Apache/cPanel bersama project lain
- [docs/loadtest-report.md](docs/loadtest-report.md) — Laporan metrik observabilitas & hasil uji beban `cmd/loadtest-quiz` (#24 & #25)

## Menjalankan Secara Lokal

Prasyarat: Go, Docker (untuk PostgreSQL lokal), dan Node.js (untuk kompilasi Tailwind CSS & vendoring HTMX).

```bash
cp .env.example .env       # sesuaikan kredensial lokal bila perlu
# APP_TIMEZONE=Asia/Jakarta  # zona waktu aplikasi (default Asia/Jakarta)
make db-up                 # jalankan PostgreSQL 16 via Docker Compose
make migrate-up            # terapkan migrasi skema & seed role/settings default
make seed                  # buat akun super_admin awal (idempoten)
make test                  # unit test saja (tanpa database; integration test otomatis dilewati)
make dev                   # generate Templ, kompilasi aset, dan jalankan server
```

Aplikasi berjalan pada alamat default `http://127.0.0.1:8080` (health check **dalam** tersedia di `GET /healthz`: `status:ok` hanya bila database, kesesuaian versi skema binary, transaksi tulis rollback, dan storage tulis semuanya sehat; selain itu `503 degraded`). Di production `APP_ADDR` wajib loopback — aplikasi hanya boleh terekspos lewat reverse proxy lokal.

### API Internal & Dokumentasi OpenAPI

API JSON read-only tersedia di `/api/v1` untuk kebutuhan internal
(katalog/detail kursus, jadwal, enrollment & progres, ringkasan laporan,
verifikasi sertifikat). Autentikasi memakai session cookie login web;
endpoint admin hanya untuk super admin dan admin pembelajaran, dan tidak
ada endpoint tulis maupun API key publik.

Dokumentasi interaktif ada di `GET /api/docs` dan spesifikasi OpenAPI 3.0
di `GET /api/openapi.yaml` (dapat diimpor ke Swagger UI) — keduanya hanya
dapat dibuka admin yang sudah login. Di production dokumentasi nonaktif
secara default; aktifkan secara eksplisit dengan `API_DOCS_ENABLED=true`
bila memang diperlukan.

### Pengujian

Ada dua lapis test:

- **Unit test** (`make test`, yaitu `go test ./...`) — tidak butuh database dan harus lulus di mesin mana pun. Integration test di dalamnya **otomatis dilewati** (*skip*) bila `TEST_DATABASE_URL` tidak diset atau tidak aman.
- **Integration test** (`make test-integration`) — menjalankan seluruh suite secara serial (`go test -count=1 -p 1 ./...`) terhadap PostgreSQL sungguhan. Target ini **mewajibkan** `TEST_DATABASE_URL` dan gagal dengan pesan jelas bila variabel itu kosong atau nama databasenya tidak berakhiran `_test`.

Integration test hanya membaca `TEST_DATABASE_URL` — tidak pernah memakai `DATABASE_URL` dan tidak memuat `.env` — dan guard di `internal/testdb` menolak (melewati test, bukan menulis) URL yang nama databasenya tidak berakhiran `_test`, termasuk yang mencoba menimpa nama database lewat parameter query `dbname`/`database`. Siapkan database khusus test yang sudah dimigrasi, misalnya:

```bash
createdb inpartner_lms_test   # atau: CREATE DATABASE inpartner_lms_test;
DATABASE_URL=postgres://postgres@127.0.0.1:5432/inpartner_lms_test?sslmode=disable make migrate-up
TEST_DATABASE_URL=postgres://postgres@127.0.0.1:5432/inpartner_lms_test?sslmode=disable make test-integration
```

> **Peringatan:** jangan pernah mengarahkan `TEST_DATABASE_URL` ke database yang berisi data nyata (development bersama, staging, apalagi production). Integration test **menulis dan menghapus baris**; akhiran `_test` adalah pengaman terakhir, bukan izin untuk memakai database berisi data.

### Perintah Penting Lainnya

```bash
make build                 # kompilasi 4 binary (server, migrate, seed, ops) ke bin/
make build-linux           # cross-compile binary statis linux/amd64 ke bin/linux-amd64/
make verify-scripts        # validasi sintaks skrip operasional deploy/scripts/*.sh
make restore-drill         # uji backup terenkripsi + restore terisolasi (memerlukan DB aktif)
make test-integration      # seluruh unit + integration test (wajib TEST_DATABASE_URL berakhiran _test)
make migrate-status        # cek status migrasi Goose
make migrate-down          # rollback satu langkah migrasi (production: guard token, lihat docs/deployment.md)
make lint                  # gofmt-check + staticcheck + govulncheck + shellcheck + npm audit + vet
make frontend-check        # sintaks + perilaku JS (history purge, error partial, autosave) + cek a11y statis
make generated-check       # file hasil generate (templ/CSS/HTMX) tidak drift dari sumbernya
```

## Progres Pengembangan

- **Phase 1 — Architecture & Database:** Selesai (ADR, arsitektur modul, ERD, transaksi kritis, migrasi Goose `00001` & `00002`).
- **Phase 2 — Project Foundation:** Selesai (konfigurasi env, `pgxpool`, storage lokal non-publik, logger `slog`, Argon2id, `/healthz`, `cmd/migrate`, `cmd/seed`).
- **Phase 3 — Authentication, User Management & RBAC:** Selesai (login/logout, session DB, CSRF, rate limiter, registrasi eksternal + approval/daftar ulang, manajemen user internal, `must_change_password`, matriks RBAC 4 role).
- **Phase 4 — Learning Management:** Selesai (katalog kursus publik/internal, penugasan instruktur, modul, pelajaran, upload/unduh materi aman, jadwal pelatihan & absensi manual, enrollment transaksional, halaman belajar peserta).
- **Phase 5 — Assessment & Progress:** Selesai (kuis/asesmen pilihan ganda & benar/salah, timer server-side, penilaian otomatis tanpa bocor kunci jawaban, pelacakan `lesson_progress`, halaman `/my-progress`, evaluasi completion policy).
- **Phase 6 — Certificate & Reporting:** Selesai (penerbitan sertifikat otomatis & manual idempoten, penomoran `certificate_sequences`, PDF vektor + QR code pure-Go, retry PDF gagal otomatis terbatas + retry manual, verifikasi publik `/verify/{token}`, pencabutan sertifikat, dashboard KPI, laporan & ekspor CSV aman, Audit Log viewer, dan Pengaturan Sistem Super Admin).
- **Phase 7 — Hardening, Backup/Restore & Production Deployment:** Skrip & runbook selesai, **belum go-live** (konfigurasi Nginx + TLS & rate limiting, unit systemd hardened + backup timer harian, skrip backup terenkripsi offsite, restore, restore-drill, atomic release deploy, rollback, dan runbook [docs/deployment.md](docs/deployment.md); eksekusi `restore-drill.sh` pada VPS target adalah gate wajib sebelum Go-Live sesuai ADR-002 — sampai drill itu lulus di VPS target, production belum boleh dinyatakan siap).
- **Batch 1–5 — Perbaikan bug & tech debt (Desember 2026):** keamanan registrasi/rate-limit/body-limit, integritas pembelajaran, kebenaran data (autosave asesmen, `APP_TIMEZONE`), fondasi test & operasi aman, dan penutupan sisa temuan (error handler jujur, thumbnail atomik, retry PDF sertifikat ter-claim & terbatas, redaksi PII audit, CSRF token diturunkan, CSP ketat, refactor pemecahan service).
- **API internal + perbaikan analisis-2 Batch 1–4 (Desember 2026):** API JSON read-only `/api/v1` + OpenAPI (ADR-011), penutupan temuan analisis menyeluruh kedua (link jadwal tidak bocor, completion tidak vakum, review asesmen aman saat retake, kontrak JSON API, operasi backup AEAD/restore/rollback terikat target, frontend HTMX/gzip/thumbnail/keyset snapshot, CI lint/audit + Dependabot, composite FK `00009`–`00010`, audit append-only trigger UPDATE+DELETE, re-auth & otorisasi service-level). **Migration `00003`–`00010` wajib dijalankan sampai versi terakhir sebelum binary terbaru melayani traffic** (lihat docs/deployment.md untuk kebenaran down per versi; `00008` ireversibel untuk token verifikasi lama).
- **Perbaikan analisis-3 & penguatan pra-produksi (Desember 2026):** rantai audit hash v2 + `migrate verify-audit` (migration `00011`), completion tidak lagi lewat jadwal batal/kursus terarsip, operasi backup/restore/rollback terikat kompatibilitas binary↔skema dan kepemilikan storage, snapshot HTMX history dimatikan (halaman terautentikasi tidak disimpan di `sessionStorage`; HTML terautentikasi `private, no-store`), error partial HTMX ter-swap dengan fokus/`aria-busy`, autosave asesmen terserialisasi + beacon flush, cursor katalog bertanda tangan dengan snapshot waktu database, thumbnail dinormalisasi (orientasi EXIF diterapkan, metadata dibuang, gambar beranimasi ditolak, deskriptor `srcset` jujur), dan gate CI JS/a11y/generated-diff. Token verifikasi sertifikat hanya ditampilkan sekali saat dibuat/dibuat ulang (yang disimpan hanya hash-nya). Selanjutnya ditambahkan juga pemisahan global advisory lock transaksi non-audit (`WithNonAuditTx`, #24), metrik observabilitas HTTP & lock DB + laporan uji beban 100 pengguna (`docs/loadtest-report.md`, #25), MFA TOTP + kode pemulihan opsional (`MFA_ENCRYPTION_KEY`, migration `00014`, #19), dan skrip verifikasi gerbang Go-Live (`deploy/scripts/verify-golive.sh`, #44). **Migration `00003`–`00014` wajib dijalankan sampai versi terakhir sebelum binary terbaru melayani traffic** (`00012_user_avatar.sql`, `00013_perf_indexes.sql`, `00014_user_mfa.sql`).

## Continuous Integration (GitHub Actions)

Workflow [.github/workflows/ci.yml](.github/workflows/ci.yml) berjalan otomatis pada `push` dan `pull_request` ke `main` untuk memverifikasi:
- Sintaks seluruh skrip operasional (`make verify-scripts`), `gofmt -l` bersih, `go vet ./...`, `staticcheck` + `govulncheck` (versi tool dipin di Makefile), `shellcheck -S warning` pada `deploy/scripts/*.sh`, `npm audit --audit-level=high` untuk dependensi build CSS, cek perilaku JS + a11y statis (`make frontend-check`), cek drift file hasil generate templ/CSS/HTMX (`make generated-check`), dan cross-compile 4 binary statis Linux (`make build-linux`). GitHub Actions dipin per commit SHA; Dependabot memantau gomod, npm, dan github-actions mingguan.
- Migrasi Goose, seeding idempoten, seluruh unit test & integration test (`go test -race -count=1 -p 1 ./...`) terhadap service **PostgreSQL 16** dengan database ephemeral `inpartner_lms_ci_test` (`DATABASE_URL` untuk migrasi/seed dan `TEST_DATABASE_URL` untuk integration test menunjuk database yang sama, sehingga suite integrasi benar-benar berjalan di CI), serta simulasi penuh `deploy/scripts/restore-drill.sh`.
