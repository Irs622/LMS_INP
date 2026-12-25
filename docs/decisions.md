# Catatan Keputusan Arsitektur & Produk (ADR / PDR) — INPARTNER LMS

Dokumen ini mencatat seluruh keputusan arsitektur dan aturan bisnis yang telah disepakati untuk MVP **INPARTNER LMS** (**PT Inpartner Optima Integra**). Tidak ada perubahan mayor yang boleh dilakukan terhadap keputusan di dokumen ini tanpa analisis dampak dan persetujuan eksplisit.

---

## ADR-001: Modular Monolith dengan Server-Rendered Stack

- **Status:** Disetujui (Baseline Tetap)
- **Keputusan:** Aplikasi dibangun sebagai **Modular Monolith** menggunakan **Go**, **Chi**, **Templ**, **HTMX**, **Tailwind CSS (+ daisyUI)**, **pgx**, **Goose**, dan **PostgreSQL**.
- **Larangan Eksplisit:** Tidak menggunakan microservices, Kubernetes, Redis, message broker, React/Next.js/SPA terpisah, atau layer abstraksi/repository generik yang berlebihan.
- **Alasan & Trade-off:**
  - Target pengguna awal `< 50` pengguna pada 1 VPS (`2 vCPU`, `4 GB RAM`, `30–40 GB SSD/NVMe`, anggaran maksimal `IDR 150.000/bulan`).
  - Binary Go tunggal + PostgreSQL mengonsumsi memori minimal (< 512 MB saat idle/beban normal) dengan latensi rendah tanpa kompleksitas sinkronisasi state SPA atau orkestrasi kontainer.
  - Modularitas dijaga melalui batas package `internal/<modul>` dan aturan dependensi satu arah (lihat [architecture.md](architecture.md)).

---

## ADR-002: Model Deployment Development vs Production

- **Status:** Disetujui
- **Keputusan:**
  - **Development:** Docker Compose hanya untuk menjalankan PostgreSQL secara lokal; aplikasi Go dijalankan secara native via `go run`; migrasi database dikelola menggunakan Goose; Tailwind CSS dikompilasi saat build dan `htmx.min.js` disimpan sebagai aset statis lokal.
  - **Production:** Ubuntu LTS VPS; aplikasi Go sebagai compiled binary yang dikelola oleh `systemd`; PostgreSQL native (bukan wajib Docker); Nginx sebagai reverse proxy & terminasi TLS (HTTPS); backup database (`pg_dump`) dan file upload secara terjadwal ke offsite storage.
  - **Pengecualian, server bersama (24 Desember 2026):** bila port 80/443 sudah dipegang Apache milik project lain (misalnya cPanel), reverse proxy dan TLS memakai vhost Apache (`deploy/apache/`, `docs/deployment-cpanel.md`). Bagian lain dari keputusan ini tetap berlaku.
- **Syarat Kesiapan Production:** Dokumentasi wajib mencakup instalasi, konfigurasi environment, migrasi database, rollback aplikasi, backup, dan restore. Deployment **dilarang dinyatakan production-ready** sebelum uji coba backup dan restore berhasil diverifikasi secara end-to-end.

---

## ADR-003: Session Berbasis PostgreSQL (Tanpa Redis)

- **Status:** Disetujui
- **Keputusan:** Autentikasi menggunakan session cookie dengan penyimpanan state di tabel `sessions` pada PostgreSQL.
- **Detail Teknis:**
  - Token session mentah (32 byte acak kriptografis, encoded base64url) dikirim hanya melalui cookie `HttpOnly`, `SameSite=Lax`, `Secure` (wajib di production), `Path=/`; di production nama cookie otomatis berprefix `__Host-` (browser menegakkan `Secure` + `Path=/` + tanpa `Domain`, menutup cookie-tossing subdomain). Konsekuensi deploy pertama dengan prefix ini: semua user logout **sekali** karena nama cookie berubah.
  - Database hanya menyimpan hash SHA-256 hex dari token (`sessions.token_hash`), bukan token mentah. Token CSRF diturunkan dari token sesi (migration `00007`), tidak disimpan.
  - Sesi memiliki idle timeout (`SESSION_IDLE_TIMEOUT_MINUTES`, `sessions.last_seen_at` migration `00008`) selain TTL absolut, dan dirotasi setelah login/ganti password.
  - Penonaktifan user (`inactive`/`suspended`), logout, atau penggantian password segera mengisi `revoked_at = NOW()` pada session terkait.
- **Alasan:** Dengan skala `< 50` pengguna, query lookup session berindeks `token_hash` di PostgreSQL memakan waktu sub-milidetik sehingga meniadakan kebutuhan Redis sambil tetap menjamin *immediate session revocation*.

---

## ADR-004: Keunikan Enrollment, Keterkaitan Schedule Opsional, dan Visibilitas Course

- **Status:** Disetujui (Konfirmasi Produk #1)
- **Keputusan:**
  - Satu pengguna hanya dapat memiliki maksimal **1 enrollment per course** (`UNIQUE (user_id, course_id)`).
  - Kolom `enrollments.schedule_id` bersifat **opsional** (`NULL` diperbolehkan), dengan composite foreign key `(schedule_id, course_id) REFERENCES training_schedules(id, course_id)` untuk menjamin bahwa jadwal yang dipilih benar-benar milik course yang sama.
  - Setiap course memiliki konfigurasi `enrollment_mode`: `admin_only` (hanya didaftarkan admin) atau `self_enroll` (peserta aktif yang memenuhi syarat boleh mendaftar sendiri).
  - Setiap course memiliki visibilitas `audience`: `all` (internal dan eksternal) atau `internal_only` (hanya pengguna kategori `internal`).
- **Dampak:** Pengguna eksternal tidak dapat melihat di katalog maupun mendaftar pada course bertipe `internal_only`. Aturan ini ditegakkan di query database dan handler server.

---

## ADR-005: Registrasi Ulang Pengguna Ditolak & Onboarding Tanpa SMTP di MVP

- **Status:** Disetujui (Konfirmasi Produk #3)
- **Keputusan:**
  - **Tanpa SMTP di MVP:** Sistem tidak mengirim email verifikasi atau email reset password pada fase MVP.
  - Administrator membuat akun internal (atau melakukan reset password akun) dengan password sementara dan mengaktifkan flag `users.must_change_password = TRUE`. Middleware wajib memaksa pengguna mengganti password sebelum mengakses fitur LMS lainnya.
  - **Registrasi Eksternal & Penolakan:** Pengguna eksternal yang pendaftaran sebelumnya berstatus `rejected` **diperbolehkan mendaftar ulang** menggunakan email yang sama.
- **Implementasi Skema:**
  - `users.email` tetap unik secara global.
  - `registration_requests` mengizinkan banyak histori pengajuan per `user_id`, namun dibatasi oleh *partial unique index* `WHERE status = 'pending'` sehingga satu user hanya boleh memiliki maksimal 1 permintaan aktif berstatus `pending`.
  - Saat user berstatus `inactive` (bekas `rejected`) mendaftar ulang, data baru **di-stage** pada baris `registration_requests` `pending` (`is_reapplication`, `pending_*`, migration `00003`) dan **tidak menimpa akun lama** sebelum admin menyetujui; approval menerapkan data staged secara transaksional, rejection membuangnya. Seluruh histori keputusan sebelumnya dipertahankan. (Klaim lama "memperbarui profil & password akun inactive saat daftar ulang" sudah tidak berlaku — itu temuan kritis analisis pertama.)

---

## ADR-006: Cakupan Soal Assessment Auto-Graded & Absensi Manual

- **Status:** Disetujui (Konfirmasi Produk #2)
- **Keputusan:**
  - Tipe soal assessment pada MVP dibatasi pada soal **auto-graded**: `single_choice` (Pilihan Ganda Tunggal) dan `true_false` (Benar/Salah). Soal esai/multi-select ditunda ke pasca-MVP.
  - Setiap soal wajib memiliki tepat satu opsi benar (`partial unique index` pada `question_options (question_id) WHERE is_correct = TRUE`).
  - Penilaian dihitung 100% di server saat submit; kunci jawaban (`is_correct`) **tidak pernah** dikirim ke template atau respons peserta sebelum penilaian selesai.
  - **Absensi Pelatihan:** Tabel `schedule_attendances` disertakan di MVP dengan pencatatan manual (`present` | `absent` | `excused`) oleh `Instructor` (khusus course yang ditugaskan) atau `Learning Admin`/`Super Admin`.
- **Dampak:** Bila course mengaktifkan `require_attendance = TRUE`, peserta wajib memiliki status `present` pada jadwal terkait (atau jadwal di enrollment) agar memenuhi syarat kelulusan dan penerbitan sertifikat otomatis.

---

## ADR-007: Penerbitan Sertifikat Otomatis, PDF Pure-Go, dan Retry Terpisah

- **Status:** Disetujui (Konfirmasi Produk #4)
- **Keputusan:**
  - **Format Nomor Default:** `INP/CERT/YYYY/00001` (prefix `INP/CERT` dapat dikonfigurasi di `system_settings`). Penomoran tahunan dijaga konsistensinya secara transaksional melalui tabel `certificate_sequences` (`year`, `last_number`).
  - **Satu Sertifikat per Enrollment:** Dijamin dengan `UNIQUE (enrollment_id)` pada tabel `certificates`.
  - **Token Verifikasi:** Token acak kriptografis minimal 32 karakter (URL-safe hex/base64url) yang unik dan tidak dapat ditebak untuk halaman verifikasi publik `/verify/{token}`. Di database hanya hash SHA-256-nya yang disimpan (`verification_token_hash`, migration `00008`); kebocoran DB tidak menghasilkan link yang dapat dipakai, dan Nginx tidak mencatat URL verifikasi.
  - **Snapshot Immutabel:** Nama penerima (`recipient_name_snapshot`), judul course (`course_title_snapshot`), dan nama/jabatan penandatangan disimpan langsung pada baris `certificates` saat diterbitkan sehingga tidak berubah bila user mengubah profil di kemudian hari.
  - **Pemisahan Transaksi DB & Render PDF:** Penerbitan record sertifikat di DB terjadi di dalam transaksi atomik. Pembuatan file PDF menggunakan library pure-Go (tanpa headless Chromium agar hemat RAM) dijalankan setelah commit dengan status `pdf_status` (`pending` | `generated` | `failed`). Jika render PDF gagal, sertifikat tetap tercatat sah dan dapat di-retry secara idempoten.

---

## ADR-008: Penyimpanan File Upload Non-Publik & Video Eksternal

- **Status:** Disetujui
- **Keputusan:**
  - File materi pembelajaran (PDF, DOCX, PPTX, gambar) dan file PDF sertifikat disimpan di direktori lokal di luar root publik Nginx (mis. `/var/lib/inpartner-lms/storage/`).
  - Nama file di disk menggunakan kunci acak (`storage_key` UUID) tanpa mengeksekusi konten.
  - Validasi upload memeriksa ukuran maksimum, ekstensi yang diizinkan, serta *magic bytes* / MIME type di sisi server.
  - Akses unduh file selalu melewati handler Go terautentikasi yang memverifikasi enrollment atau hak akses course (`Content-Disposition: attachment` dan `X-Content-Type-Options: nosniff`).
  - **Larangan Upload Video Mentah:** Dengan kapasitas disk VPS `30–40 GB`, materi video menggunakan URL embed eksternal (`lessons.video_url`), bukan upload file video ke VPS.

---

## ADR-009: Bahasa Antarmuka & Matriks RBAC (Super Admin vs Learning Admin)

- **Status:** Disetujui (Konfirmasi Produk #4 & Batas RBAC)
- **Keputusan:**
  - Bahasa utama antarmuka pengguna (UI) dan teks sertifikat adalah **Bahasa Indonesia**.
  - Satu pengguna dapat memiliki lebih dari satu role (`user_roles`), dengan evaluasi izin berbasis serikat (*union*) dari semua role aktif yang dimiliki.
  - Pemisahan tegas antara kategori akun (`internal` | `external`) dan role otorisasi (`super_admin`, `learning_admin`, `instructor`, `learner`).

### Matriks Hak Akses (RBAC)

| Kemampuan / Resource | `super_admin` | `learning_admin` | `instructor` | `learner` |
|---|---|---|---|---|
| Kelola Role & Assign `super_admin` | Ya | Tidak | Tidak | Tidak |
| Pengaturan Sistem (`system_settings`) | Ya | Tidak | Tidak | Tidak |
| Lihat Audit Log | Ya | Ya (Read-only) | Tidak | Tidak |
| Kelola User Internal & Eksternal (non-super_admin) | Ya | Ya | Tidak | Tidak |
| Approval / Reject Registrasi Eksternal | Ya | Ya | Tidak | Tidak |
| CRUD Course, Modul, Materi, Jadwal, Enrollment | Ya | Ya | Materi/Jadwal course yg ditugaskan saja* | Tidak |
| CRUD Assessment & Soal | Ya | Ya | Course yang ditugaskan saja | Tidak |
| Input Absensi & Lihat Progres/Hasil Peserta | Ya | Ya | Course yang ditugaskan saja | Progres/Hasil sendiri |
| Terbitkan Manual / Cabut Sertifikat & Retry PDF | Ya | Ya | Tidak | Lihat/Unduh milik sendiri |
| Laporan & Ekspor CSV | Ya | Ya | Ringkasan course yang ditugaskan | Tidak |
| Akses Pembelajaran & Ujian (sebagai peserta) | Jika enrolled | Jika enrolled | Jika enrolled (bukan course yg diajar sendiri*) | Ya (jika enrolled) |

*\*Catatan batas konflik kepentingan: Instructor yang di-assign ke sebuah course bertugas mengelola materi, absensi, dan memantau hasil peserta pada course tersebut; secara default sistem tidak menggabungkan peran peserta dan pengajar pada enrollment yang sama kecuali diaktifkan secara eksplisit melalui role `learner`.*

---

## ADR-010: Umpan Balik Status Akun Saat Login (UX vs Account Enumeration)

- **Status:** Disetujui (Trade-off Terdokumentasi)
- **Keputusan:** Saat autentikasi pada `POST /login` (`internal/auth/handler.go`), kredensial yang valid pada akun non-aktif tetap menampilkan pesan status spesifik sesuai kondisi akun:
  - Akun `inactive` dengan pengajuan `pending`: informasi bahwa akun menunggu persetujuan administrator.
  - Akun dengan pengajuan terakhir `rejected`: informasi penolakan beserta `review_notes` admin dan arahan daftar ulang.
  - Akun `suspended`: informasi bahwa akun ditangguhkan oleh administrator.
  - Password salah atau email tidak terdaftar: pesan generik `"Email atau kata sandi tidak valid."`
- **Alasan & Trade-off:**
  - Sesuai **ADR-005**, MVP beroperasi **tanpa SMTP/email notifikasi**, sehingga halaman login merupakan satu-satunya kanal mandiri bagi pendaftar eksternal untuk mengetahui apakah pengajuan disetujui, menunggu, atau ditolak agar dapat memperbaiki data saat daftar ulang.
  - Trade-off-nya adalah sinyal keberadaan email bila penyerang mengetahui sekaligus pasangan email + password yang benar atau mencoba akun berstatus khusus.
- **Kontrol Kompensasi:**
  - `LoginRateLimiter` per-IP dan per-email (5 percobaan gagal per 5 menit) yang dilindungi oleh `TrustedRealIP` (`TRUSTED_PROXIES`) sehingga header forwarding tidak dapat dipalsukan langsung oleh klien.
  - Verifikasi Argon2id dengan *bounded concurrency semaphore* (maks. 4 paralel) mencegah *brute-force* berkecepatan tinggi maupun OOM.
  - Seluruh percobaan gagal dan perubahan status akun tercatat pada `audit_logs` dan log terstruktur `slog`.

---

## ADR-011: API Internal Read-Only & Dokumentasi OpenAPI

- **Status:** Disetujui (Desember 2026)
- **Keputusan:** Tersedia API JSON **read-only** di `/api/v1` untuk kebutuhan internal (integrasi/dashboard internal), terdokumentasi OpenAPI 3.0 di `internal/api/openapi.yaml`. **Bukan** API publik: tidak ada API key, tidak ada endpoint tulis, dan tidak ada janji kompatibilitas eksternal.
- **Autentikasi & Otorisasi:**
  - Memakai session cookie login web yang sama (termasuk prefix `__Host-` di production); `must_change_password` menghasilkan `403` JSON, bukan redirect HTML.
  - Audience `internal_only` ditegakkan persis seperti web; kursus internal bagi yang tidak berhak membalas `404` yang sama dengan slug tidak ada (bukan oracle keberadaan).
  - Link/lokasi meeting jadwal hanya untuk peserta enrolled pada jadwal/kursus terkait dan admin; daftar jadwal publik API tidak memuatnya.
  - Endpoint admin (jadwal/enrollment/ringkasan laporan) hanya `super_admin`/`learning_admin`; DTO tidak pernah memuat email, token, hash, atau kunci jawaban.
- **Kontrak:** Route API terpisah dari grup middleware web (tanpa CSRF form/redirect), sehingga semua error adalah JSON terstruktur (`401`/`403`/`404`/`405`/`429` dengan `Retry-After`/`500`), respons `Cache-Control: no-store`, dan health API publik melaporkan `503` JSON saat database mati. Spesifikasi OpenAPI adalah kontraknya; contract test memeriksa path/status terhadap router nyata.
- **Dokumentasi:** `GET /api/docs` (interaktif, aset lokal tanpa CDN) dan `GET /api/openapi.yaml` hanya untuk admin yang sudah login, dikendalikan `API_DOCS_ENABLED` dan **nonaktif default di production**; mengaktifkannya di production adalah keputusan operator yang disadari (lihat deployment.md).
- **Alasan & Trade-off:** Kebutuhan integrasi internal dilayani tanpa membuka permukaan tulis/API key yang harus diamankan dan didukung selamanya. Bila kelak dibutuhkan API publik/tulis, itu keputusan ADR baru dengan model autentikasi (API key/OAuth), versioning, dan rate limit tersendiri.

---

## ADR-012: Pemisahan `audit.AcquireChainLock` dari Transaksi Non-Audit (#24)

- **Status:** Disetujui & Diimplementasikan (Desember 2026)
- **Konteks:**
  - Sebelumnya `database.WithTx` mengambil global transaction advisory lock `pg_advisory_xact_lock(audit.ChainLockKey)` (`7182930411`) pada awal **semua** transaksi tulis agar penulisan ke `audit_logs` terurut rapi untuk hash chain v2 serta mencegah *deadlock* dengan urutan tetap `ChainLock -> row lock`.
  - Akibatnya, operasi tulis berfrekuensi tinggi yang **tidak menulis** ke `audit_logs` (seperti autosave jawaban kuis `SaveDraftAnswers`) ikut mengantre di kunci global yang sama saat ada lonjakan transaksi submit kuis/enrollment/sertifikat.
  - Selain itu, uji beban awal (`80` pengguna bersamaan, `DB_MAX_CONNS=10`) menemukan bug konkurensi tersembunyi pada `audit.Write` saat dipanggil langsung lewat `*pgxpool.Pool` (contoh: unduhan sertifikat bersamaan `certificate.downloaded`): CTE tunggal `WITH lock AS (SELECT pg_advisory_xact_lock($7)), prev AS (...)` di bawah isolasi `READ COMMITTED` mengambil *snapshot* `prev` sebelum `pg_advisory_xact_lock` selesai ditunggu, sehingga menyebabkannya bercabang di baris `569` pada baseline benchmark.
- **Keputusan:**
  1. Memperkenalkan `database.WithNonAuditTx` (`internal/database/database.go`) untuk transaksi tulis yang **dijamin tidak menulis** ke `audit_logs`. Wrapper `nonAuditTx` mengimplementasikan `audit.NonAuditTxMarker` (`NonAuditTx() bool`) dan **tidak** mengambil `audit.ChainLockKey`.
  2. Menambahkan guard runtime `audit.ErrWriteForbiddenInNonAuditTx` di `audit.AcquireChainLock` dan `audit.Write` (`internal/audit/audit.go`), diuji oleh unit test `TestWriteAndAcquireChainLockRefuseNonAuditTx` serta integration test konkuren `TestWithNonAuditTxConcurrentAndGuardIntegration`. Setiap upaya menulis audit dari transaksi non-audit langsung gagal dengan error jelas (mustahil terjadi *lock upgrade* `row lock -> ChainLock` atau *AB-BA deadlock*).
  3. Memindahkan `SaveDraftAnswers` (`internal/assessment/learner.go`) ke `database.WithNonAuditTx`. Bila saat pemeriksaan ternyata percobaan kuis sudah kedaluwarsa, transaksi non-audit keluar bersih lalu mendelegasikan finalisasi ke `finalizeExpiredAttempt` yang berjalan di atas `database.WithTx` (mengambil `ChainLock` sebelum row lock) sebelum mengembalikan `ErrAttemptExpired`.
  4. Memperbaiki `audit.Write` untuk caller `*pgxpool.Pool` (`txBeginner`) agar membuka transaksi eksplisit, memanggil `AcquireChainLock(ctx, tx)` lebih dahulu sebelum `insertAuditRow`, lalu `Commit` (`TestConcurrentPoolWriteChainIntegrityIntegration` dengan 24 goroutine konkuren + `VerifyChain`).
- **Transaksi yang Tetap Memakai `database.WithTx`:**
  - `StartAttempt`, `SubmitAttempt`, `finalizeExpiredAttempt`, `RecordCompletion`, manajemen kursus/user/enrollment/sertifikat/jadwal karena menyentuh tabel bisnis sekaligus menulis event `audit_logs` dalam transaksi atomik yang sama.
- **Hasil Benchmark Terukur (Lokal Docker PostgreSQL 16.16, `DB_MAX_CONNS=10`, 80 user, 8 soal, think 400ms):**
  - **Sebelum (baseline #24):** `Autosave jawaban` (306 req, 0 fail): `p50=77ms`, `p95=466ms`, `p99=542ms`, `max=558ms`; `Kirim jawaban` (80): `p50=1963ms`, `p95=2371ms`, `p99=2402ms`; `Antrean kunci audit (#24): p95=9 max=9 (106 sampel)`; baseline sempat memutus rantai audit di baris `569` akibat bug CTE pool-level sebelum diperbaiki.
  - **Sesudah (#24):** `Autosave jawaban` (303 req, 0 fail): `p50=13ms`, `p95=26ms`, `p99=30ms`, `max=41ms` (penurunan latency `p95` ~18x); `Kirim jawaban` (80): `p50=2069ms`, `p95=2371ms`, `p99=2425ms`; `migrate verify-audit` bersih (`total=453`, `v2=453`, `legacy=0`, `broken_id=0`).

---

## ADR-013: Evaluasi & Roadmap Autentikasi Lanjutan (MFA TOTP, SSO OIDC, Reset Password, Passkey) (#19)

- **Status:** Disetujui (Tahap 1 TOTP MFA Diimplementasikan — Desember 2026)
- **Konteks:** Sistem membutuhkan jalur autentikasi lanjutan yang selaras dengan arsitektur *modular monolith* INPARTNER LMS (session PostgreSQL, cookie `__Host-`, RBAC backend 4 role, `must_change_password`, tanpa SMTP pada MVP sesuai ADR-005, rantai audit `audit_logs`, dan ketergantungan minimal bebas CVE via `govulncheck`).
- **Hasil Evaluasi Library & Pendekatan:**
  1. **MFA TOTP + Kode Pemulihan (Dipilih & Diimplementasikan — Tahap 1):**
     - **Library:** `github.com/pquerna/otp` (`v1.5.0`) untuk RFC 6238 TOTP (`SHA-1`, `6` digit, `30s`) + `github.com/skip2/go-qrcode` (sudah tersedia di `go.mod`) untuk kode QR `data:image/png;base64,...` (diizinkan oleh CSP `img-src 'self' data:`). Terverifikasi bersih oleh `govulncheck`.
     - **Desain Keamanan:** Migration `00014_user_mfa.sql` menambahkan `user_mfa`, `user_mfa_recovery_codes`, dan `mfa_challenges`. Secret TOTP dienkripsi AES-256-GCM menggunakan `MFA_ENCRYPTION_KEY` (32 byte hex/base64, opsional pada `.env`: fitur enrollment dinonaktifkan aman bila belum dikonfigurasi, dan wajib gagal tertutup / fail-closed bila akun sudah MFA-aktif tetapi kunci server hilang). Proteksi *replay* `last_used_step`, 8 kode pemulihan sekali pakai di-hash SHA-256 berdomain per `user_id`, token challenge 5 menit (`__Host-inpartner_session_mfa` di production), rate limiter `5/5m` per IP+user ditambah batas 10 kode salah per jam per akun dari IP mana pun, pencabutan sesi perangkat lain saat aktivasi/penonaktifan, serta audit lengkap (`auth.mfa_challenge_created`, `auth.mfa_enabled`, `auth.mfa_failed`, `auth.mfa_recovery_regenerated`, `auth.mfa_disabled`). Pengguna yang kehilangan autentikator dan semua kode pemulihan dibantu admin lewat halaman Ubah Pengguna (`user.mfa_reset_by_admin`: wajib kata sandi admin, tidak bisa untuk akun sendiri, dan akun Super Admin hanya oleh Super Admin lain), jadi sediakan minimal dua Super Admin.
     - **Alasan:** Sepenuhnya offline/self-hosted (tidak bergantung layanan SMS atau SMTP/eksternal), mudah diaktifkan opsional per akun melalui `/profile/mfa`, dan kompatibel langsung dengan cookie session PostgreSQL dan alur wajib ganti sandi (`must_change_password`).
  2. **Enterprise SSO / OAuth 2.0 & OIDC (Roadmap Tahap 2):**
     - **Library rekomendasi:** `github.com/coreos/go-oidc/v3` + `golang.org/x/oauth2`.
     - **Integrasi:** Tabel `user_identities (provider, subject, user_id)` memetakan akun IdP perusahaan ke tabel `users` dan `sessions` yang ada, dengan PKCE + `state` + `nonce` terikat session cookie dan kebijakan *account linking* ketat (tidak melakukan auto-link berbasis email belum terverifikasi untuk akun berhak istimewa seperti `super_admin`).
  3. **Reset Password Mandiri Berbasis Email (Roadmap Tahap 2 — Bergantung ADR-005 SMTP):**
     - Menunggu keputusan pengaktifan SMTP transaksional (saat ini dinonaktifkan sesuai ADR-005). Bila SMTP diaktifkan, gunakan token SHA-256 acak TTL 15 menit pada tabel `password_reset_tokens`, validasi rate limit IP+email, serta rotasi session penuh seperti `ChangePasswordAndRotate`.
  4. **Passkey / WebAuthn (Roadmap Tahap 3):**
     - **Library rekomendasi:** `github.com/go-webauthn/webauthn`, menambahkan tabel `webauthn_credentials` dan penyimpanan challenge JSON jangka pendek, terutama untuk akun `super_admin` / `learning_admin` sebagai peningkatan tahan phishing setelah adopsi TOTP MFA berjalan.
