# Laporan Observabilitas & Uji Beban (#25 & #24)

Dokumen ini merangkum penambahan metrik observabilitas produksi serta hasil uji beban nyata menggunakan harness internal `cmd/loadtest-quiz` terhadap server Go + PostgreSQL 16.

---

## 1. Penambahan Metrik Observabilitas (#25)

Metrik tetap bersifat **log-only** tiap `5 menit` via `slog` di `cmd/server/metrics.go` (`runMetricsLoop`), tanpa membuka endpoint HTTP baru ke publik (menjaga permukaan serangan sekecil mungkin):

1. **`http request metrics`** (`internal/web/metrics.go`, `HTTPMetrics`):
   - Memakai *reservoir sampling* terbatas (`maxMetricSamples = 8192`, ~64 KiB batas atas memori) dengan exclusion `/healthz` agar probing health check tidak mengaburkan latency aplikasi.
   - Field yang dicatat per interval 5 menit: `requests`, `status_4xx`, `status_429`, `status_5xx`, `p50_ms`, `p95_ms`, `p99_ms`, `max_ms`.
2. **`database lock metrics`** (`cmd/server/metrics.go`, `readDBLockStats`):
   - Membaca `pg_stat_activity` pada database aktif saat ini.
   - Field yang dicatat per interval 5 menit: `active_queries`, `waiting_locks`, `waiting_advisory`, `longest_tx_seconds`.
3. **Metrik eksisting yang tetap dipertahankan:**
   - `database pool metrics` (`in_use`, `idle`, `max`, `acquires`, `waits`, `wait_ms`, `canceled`)
   - `certificate pdf queue metrics` (`due`, `waiting`, `exhausted`, `oldest_due_seconds`)

---

## 2. Skenario & Lingkungan Uji Beban (`cmd/loadtest-quiz`)

Harness `cmd/loadtest-quiz` diperluas untuk skenario penuh (`-browse=true`, default):
- Tiap run otomatis menyiapkan user peserta, kursus terpublikasi, **1 modul + 1 materi non-wajib terpublikasi**, serta kuis dengan soal acak.
- Alur per pengguna virtual: `POST /login` -> `GET /courses` & `GET /courses/{slug}` -> `GET /learn/courses/{courseID}/lessons/{lessonID}` -> mulai kuis (`StartAttempt`) -> autosave berantai tiap `think=400ms` (`SaveDraftAnswers`) -> kirim jawaban (`SubmitAttempt`) -> verifikasi hasil & unduh PDF sertifikat.
- Konfigurasi uji beban lokal:
  - Database: PostgreSQL 16.16 (Docker container `inpartner_lms_postgres`)
  - Pool aplikasi: `DB_MAX_CONNS=10`, `DB_MIN_CONNS=2`
  - Target HTTP: `http://127.0.0.1:18080`, batas lulus `p95 <= 5s` (`-max-p95 5s`)

---

## 3. Hasil Pengukuran Nyata

### A. Perbandingan Pemisahan Advisory Lock (#24): 80 Pengguna Konkuren, 8 Soal (`-browse=false`)

| Metrik | Baseline (Sebelum #24) | Sesudah #24 (`WithNonAuditTx`) | Perubahan |
|---|---:|---:|---|
| `Autosave jawaban` (jumlah / gagal) | 306 / 0 gagal | 303 / 0 gagal | Stabil |
| `Autosave jawaban` latency (`p50 / p95 / p99 / max`) | `77ms / 466ms / 542ms / 558ms` | `13ms / 26ms / 30ms / 41ms` | **`p95` ~18x lebih cepat** |
| `Kirim jawaban` (jumlah / `p50 / p95 / p99`) | 80 / `1963ms / 2371ms / 2402ms` | 80 / `2069ms / 2371ms / 2425ms` | Konsisten (diserialisasi ChainLock) |
| Throughput kuis (`Permintaan kuis/dtk`) | `63.1 req/s` | `59.1 req/s` | Setara |
| Antrean kunci audit (`#24` sampel DB) | `p95=9 max=9 (106 sampel)` | `p95=9 max=9 (113 sampel)` | Bersih dari autosave |
| Integritas rantai audit (`verify-audit`) | Gagal di baris `569` (bug CTE `audit.Write` pool sebelum fix) | **PASS** (`total=453`, `v2=453`, `broken_id=0`) | Bug CTE diperbaiki di `audit.Write` |

### B. Uji Beban Skala Penuh (#25): 100 Pengguna Konkuren, 10 Soal (`-browse=true`)

Command:
`loadtest-quiz -url http://127.0.0.1:18080 -users 100 -questions 10 -think 400ms -start-window 2s -submit-window 2s -max-p95 5s`

| Tahap Operasi | Jumlah Req | Gagal | `p50` | `p95` | `p99` | `Max` |
|---|---:|---:|---:|---:|---:|---:|
| `Login` | 100 | 0 | — | `106ms` | — | — |
| `Buka katalog` (`/courses` + detail) | 200 | 0 | `9ms` | `27ms` | `51ms` | — |
| `Buka materi` (`/learn/...`) | 100 | 0 | `22ms` | `48ms` | `52ms` | — |
| `Autosave jawaban` | 467 | 0 | `8ms` | `10ms` | `18ms` | `26ms` |
| `Kirim jawaban` (`SubmitAttempt`) | 100 | 0 | `1058ms` | `1766ms` | `1780ms` | — |
| `Unduh sertifikat` (tunggu sertifikat `0.0s`) | 70 | 0 | `7ms` | `10ms` | — | — |
| **Total keseluruhan alur** | **3.477 req** | **0 gagal** | — | Lulus `< 5s` | — | — |

Ringkasan sumber daya & database pada run 100-user:
- **Throughput kuis:** `74.7` permintaan kuis/detik; `100/100` peserta selesai penuh.
- **Antrean kunci audit (`#24`):** `p95=9 max=9 (133 sampel)` selama fase start/submit.
- **Jejak proses server (`server.exe`):** `PeakWorkingSet64 = 385.6 MB`, `WorkingSet64 akhir = 86.5 MB`, total CPU `16.97s`.
- **Verifikasi audit:** `AUDIT_CHAIN total=963 v2=963 v1=0 legacy=0 broken_id=0`.

---

## 4. Analisis Bottleneck & Evaluasi Index `pg_trgm`

1. **Bottleneck utama yang diamati (`SubmitAttempt` `p95 = 1.77s–2.37s`):**
   - Penulisan serentak yang menyentuh `audit_logs` masih sengaja diserialisasi oleh `audit.AcquireChainLock` (persyaratan hash chain v2 anti-forking, `p95=9` koneksi mengantre saat `submit-window` 1–2 detik untuk 80–100 user). Untuk pola kelas LMS normal (pengguna submit bertahap, bukan serempak dalam 2 detik), latency ini aman jauh di bawah batas `5s`. Memori puncak `~385 MB` dan steady `~86 MB` juga sangat lega untuk target VPS `2 vCPU / 4 GB RAM`.
   - Setelah pemisahan `WithNonAuditTx` (#24), operasi paling sering saat ujian (`Autosave jawaban`, 467 req pada 100 user) berjalan cepat di **`p95 = 10ms` (`max = 26ms`)**.
2. **Evaluasi Index `pg_trgm` untuk Query Pencarian `ILIKE '%...%'`:**
   - Query pencarian pada katalog (`courses.title`, `courses.code`) dan daftar pengguna (`users.full_name`, `users.email`) memakai pola `ILIKE '%kata%'`.
   - Pada uji beban 100 user (`200` request buka katalog dengan data ratusan baris), `Buka katalog` mencatat **`p50 = 9ms`, `p95 = 27ms`, `p99 = 51ms`** tanpa tanda bottleneck di query pencarian.
   - **Keputusan:** Penambahan `CREATE EXTENSION pg_trgm` + index `GIN ... gin_trgm_ops` **ditunda untuk fase pasca-MVP**, karena pada jumlah ratusan hingga ribuan awal kursus/pengguna, sequential/index scan sangat murah sementara index `gin_trgm_ops` menambah biaya tulis (`UPDATE`/`INSERT`) dan membutuhkan hak `CREATE EXTENSION` (atau pre-install oleh superuser `postgres`).
   - **Ambang batas trigger & DDL siap pakai:** Aktifkan migrasi `pg_trgm` bila jumlah baris `courses` atau `users` melampaui `~5.000–10.000` baris atau metrik `http request metrics` menunjukkan `p95_ms` rute pencarian naik di atas `200ms`:
     ```sql
     CREATE EXTENSION IF NOT EXISTS pg_trgm;
     CREATE INDEX CONCURRENTLY idx_courses_title_trgm ON courses USING gin (title gin_trgm_ops);
     CREATE INDEX CONCURRENTLY idx_courses_code_trgm  ON courses USING gin (code gin_trgm_ops);
     CREATE INDEX CONCURRENTLY idx_users_name_trgm    ON users USING gin (full_name gin_trgm_ops);
     CREATE INDEX CONCURRENTLY idx_users_email_trgm   ON users USING gin (email gin_trgm_ops);
     ```
