# Spesifikasi Transaksi Kritis & Strategi Locking — INPARTNER LMS

Dokumen ini mendefinisikan batas transaksi PostgreSQL, urutan penguncian baris (*row locking order*) untuk mencegah *deadlock* dan *race condition*, serta invarian bisnis untuk 8 alur transaksi paling kritis pada **INPARTNER LMS**.

---

## Prinsip Umum Transaksi

1. **Isolation Level Default (`READ COMMITTED`)** dikombinasikan dengan penguncian pesimistis eksplisit (`SELECT ... FOR UPDATE`) dan constraint unik database (`UNIQUE` / partial unique index) untuk operasi penulisan kritis.
2. **Urutan Lock Konsisten (Anti-Deadlock):** Jika transaksi mengunci lebih dari satu tabel, urutan lock selalu mengikuti hierarki:
   `users` → `registration_requests` → `training_schedules` → `enrollments` → `assessment_attempts` → `certificate_sequences` → `certificates` → `audit_logs`.
3. **Hashing Password di Luar Transaksi DB:** Komputasi Argon2id (~50–150 ms) wajib dijalankan **sebelum** membuka `BEGIN` transaksi agar koneksi PostgreSQL tidak tertahan selama CPU/memori bekerja.
4. **Render PDF di Luar Transaksi DB:** Pembuatan file PDF sertifikat tidak pernah dilakukan di dalam transaksi database agar kegagalan I/O atau timeout tidak membatalkan pencatatan sertifikat yang sudah sah.

---

## 1. Registrasi Pengguna Eksternal (Termasuk Daftar Ulang Mantan Ditolak)

- **Tujuan:** Mendaftarkan pengguna eksternal baru berstatus `inactive` beserta permintaan persetujuan `pending`, atau mengizinkan akun `inactive` yang pernah berstatus `rejected` untuk mendaftar ulang.
- **Langkah Eksekusi:**
  1. Validasi input di server & normalisasi email (`strings.ToLower(strings.TrimSpace(email))`).
  2. Hitung `password_hash` menggunakan Argon2id **sebelum** transaksi.
  3. Mulai transaksi (`BEGIN`):
     - `SELECT id, category, status FROM users WHERE email = $1 FOR UPDATE`
     - **Kasus A — Email belum ada:**
       - `INSERT INTO users (email, password_hash, full_name, category, status, organization_name, phone) VALUES (..., 'external', 'inactive', ...)`
       - `INSERT INTO registration_requests (user_id, status, applicant_notes) VALUES ($user_id, 'pending', ...)`
     - **Kasus B — Email sudah ada:**
       - Jika `status = 'active'` atau `status = 'suspended'`, atau `category = 'internal'` → **Tolak** dengan error generik aman (`Email sudah terdaftar`).
       - Cek permintaan terakhir: `SELECT status FROM registration_requests WHERE user_id = $1 ORDER BY created_at DESC LIMIT 1`.
       - Jika sudah ada baris `pending` (atau `uq_registration_requests_one_pending_per_user` terpicu `23505`) → **Tolak** (`Pendaftaran Anda masih menunggu persetujuan admin`).
       - Jika akun `external` berstatus `inactive` dan permintaan sebelumnya `rejected`:
         - **Jangan** menimpa baris `users` sebelum disetujui admin. Simpan data baru pada kolom *staging* di `registration_requests` (`is_reapplication = TRUE`, `pending_full_name`, `pending_organization_name`, `pending_phone`, `pending_password_hash`). Data tersebut baru diterapkan ke `users` saat admin melakukan **Approve** (`pending_password_hash` dikosongkan baik saat Approve maupun Reject).
     - `INSERT INTO audit_logs (actor_user_id, action, entity_type, entity_id, metadata, ip_address)` (`registration.submitted`)
  4. `COMMIT`.

---

## 2. Approval & Rejection Registrasi Eksternal

- **Tujuan:** Memproses permintaan `pending` secara atomik dan idempoten tanpa mengizinkan dua admin menyetujui/menolak permintaan yang sama secara bersamaan.
- **Langkah Eksekusi:**
  1. Otorisasi handler: actor harus memiliki role `super_admin` atau `learning_admin`.
  2. Mulai transaksi (`BEGIN`):
     - `SELECT id, user_id, status FROM registration_requests WHERE id = $1 FOR UPDATE`
     - Jika tidak ditemukan → `404`.
     - Jika `status <> 'pending'` → **Rollback & tolak** (`Permintaan registrasi sudah diproses sebelumnya`).
     - Kunci user terkait: `SELECT id, status, category FROM users WHERE id = $user_id FOR UPDATE`
     - **Jika Approve:**
       - `UPDATE registration_requests SET status = 'approved', reviewed_by = $actor, reviewed_at = NOW(), review_notes = $notes, updated_at = NOW() WHERE id = $1`
       - `UPDATE users SET status = 'active', updated_at = NOW() WHERE id = $user_id`
       - Pastikan role `learner` diberikan secara idempoten:
         `INSERT INTO user_roles (user_id, role_id, assigned_by) SELECT $user_id, id, $actor FROM roles WHERE code = 'learner' ON CONFLICT (user_id, role_id) DO NOTHING`
       - `INSERT INTO audit_logs` (`registration.approved`)
     - **Jika Reject:**
       - Validasi `review_notes` tidak kosong (wajib alasan penolakan).
       - `UPDATE registration_requests SET status = 'rejected', reviewed_by = $actor, reviewed_at = NOW(), review_notes = $notes, updated_at = NOW() WHERE id = $1`
       - Pastikan `users.status` tetap `'inactive'`.
       - `INSERT INTO audit_logs` (`registration.rejected`)
  3. `COMMIT`.

---

## 3. Pembuatan User Internal & Penangguhan Akun (*Suspension*)

### 3A. Pembuatan User Internal (Tanpa SMTP)
1. Otorisasi: `super_admin` (boleh assign semua role termasuk `super_admin`) atau `learning_admin` (dilarang assign `super_admin`).
2. Hash password sementara dengan Argon2id di luar transaksi.
3. Dalam transaksi (`BEGIN` ... `COMMIT`):
   - `INSERT INTO users (..., category = 'internal', status = 'active', must_change_password = TRUE, created_by = $actor)`
   - Validasi minimal 1 role eksplisit dipilih; `INSERT INTO user_roles (user_id, role_id, assigned_by) ...`
   - `INSERT INTO audit_logs` (`user.internal_created`).

### 3B. Penangguhan Akun (`suspended`) & Pencabutan Session
1. Otorisasi: dilarang menangguhkan diri sendiri; `learning_admin` dilarang menangguhkan `super_admin`.
2. Dalam transaksi (`BEGIN` ... `COMMIT`):
   - `SELECT id, status FROM users WHERE id = $target FOR UPDATE`
   - `UPDATE users SET status = 'suspended', updated_at = NOW() WHERE id = $target`
   - `UPDATE sessions SET revoked_at = NOW() WHERE user_id = $target AND revoked_at IS NULL`
   - `INSERT INTO audit_logs` (`user.suspended`).
3. **Invarian:** Begitu transaksi commit, setiap request berikutnya dengan cookie lama segera ditolak oleh middleware session lookup.

---

## 4. Pendaftaran Course (*Course Enrollment*)

- **Tujuan:** Mencegah enrollment tidak sah, enrollment course yang belum `published`, enrollment `internal_only` oleh user `external`, pelampauan kapasitas jadwal, dan enrollment ganda.
- **Langkah Eksekusi:**
  1. Mulai transaksi (`BEGIN`):
     - `SELECT id, category, status FROM users WHERE id = $target_user FOR UPDATE`
       - Wajib `status = 'active'`.
     - `SELECT id, status, audience, enrollment_mode FROM courses WHERE id = $course_id`
       - Wajib `status = 'published'`.
       - Jika `audience = 'internal_only'` dan `user.category <> 'internal'` → **Tolak** (`Course ini hanya tersedia untuk pengguna internal`).
       - Jika dipanggil oleh peserta sendiri (*self-enroll*), wajib `enrollment_mode = 'self_enroll'` dan `target_user == actor`.
     - Jika `schedule_id IS NOT NULL`:
       - `SELECT id, course_id, capacity, status FROM training_schedules WHERE id = $schedule_id FOR UPDATE`
       - Wajib `course_id == $course_id` dan `status IN ('scheduled', 'ongoing')`.
       - Jika `capacity IS NOT NULL`: hitung `SELECT COUNT(*) FROM enrollments WHERE schedule_id = $schedule_id AND status = 'active'` (peserta `completed` tidak memblokir kursi baru). Jika `>= capacity`, **Tolak** (`Kuota jadwal pelatihan sudah penuh`).
     - `INSERT INTO enrollments (user_id, course_id, schedule_id, status, enrolled_by) VALUES (...)`
       - Jika melanggar `UNIQUE (user_id, course_id)` (`SQLSTATE 23505`) → **Tolak** dengan pesan ramah (`Pengguna sudah terdaftar pada course ini`).
     - `INSERT INTO audit_logs` (`enrollment.created`).
  2. `COMMIT`.

---

## 5. Memulai Percobaan Assessment (*Start Attempt*)

- **Tujuan:** Mencegah attempt melebihi `max_attempts`, mencegah dua attempt aktif sekaligus, dan menjamin peserta memiliki enrollment aktif pada course terkait.
- **Langkah Eksekusi:**
  1. Mulai transaksi (`BEGIN`):
     - Kunci enrollment: `SELECT id, user_id, course_id, status FROM enrollments WHERE id = $enrollment_id FOR UPDATE`
     - Verifikasi `user_id == principal.ID` dan `status IN ('active', 'completed')`.
     - `SELECT id, course_id, time_limit_minutes, max_attempts, is_published FROM assessments WHERE id = $assessment_id`
     - Verifikasi `course_id == enrollment.course_id` dan `is_published = TRUE`.
     - Cek soal tersedia: pastikan `COUNT(questions) > 0` dan setiap soal memiliki 1 opsi benar.
     - Tutup attempt lama yang melewati batas waktu jika masih `in_progress`:
       `UPDATE assessment_attempts SET status = 'expired' WHERE assessment_id = $assessment_id AND enrollment_id = $enrollment_id AND status = 'in_progress' AND expires_at <= NOW()`
     - Cek apakah masih ada attempt `in_progress` yang belum kadaluarsa → jika ada, kembalikan attempt tersebut (resume) atau tolak pembuatan baru.
     - Hitung total attempt sebelumnya: `SELECT COALESCE(MAX(attempt_number), 0) FROM assessment_attempts WHERE assessment_id = $assessment_id AND enrollment_id = $enrollment_id`.
     - Jika `attempt_count >= max_attempts` → **Tolak** (`Batas maksimal percobaan assessment telah tercapai`).
     - `INSERT INTO assessment_attempts (assessment_id, enrollment_id, attempt_number, status, started_at, expires_at) VALUES ($assessment_id, $enrollment_id, $next_num, 'in_progress', NOW(), NOW() + ($time_limit * INTERVAL '1 minute'))`
       - Dilindungi oleh `uq_assessment_attempts_one_in_progress`.
  2. `COMMIT`.

---

## 6. Pengiriman Jawaban & Penilaian Server-Side (*Submit Attempt*)

- **Tujuan:** Menilai jawaban secara eksklusif di server, mencegah submit ulang (*duplicate submission*), menolak submit setelah waktu habis, dan langsung mengevaluasi syarat kelulusan course jika lulus.
- **Langkah Eksekusi:**
  1. Mulai transaksi (`BEGIN`):
     - Kunci enrollment dulu sesuai urutan lock (jika potensi berlanjut ke penerbitan sertifikat):
       `SELECT id, user_id, course_id, status FROM enrollments WHERE id = $enrollment_id FOR UPDATE`
     - Kunci attempt:
       `SELECT id, assessment_id, enrollment_id, status, expires_at FROM assessment_attempts WHERE id = $attempt_id FOR UPDATE`
     - Verifikasi `attempt.enrollment_id == enrollment.id` dan `enrollment.user_id == principal.ID` (anti-IDOR).
     - Jika `attempt.status <> 'in_progress'` → **Rollback & Tolak** (`Attempt sudah disubmit atau kadaluarsa`).
     - Jika `NOW() > attempt.expires_at`:
       - `UPDATE assessment_attempts SET status = 'expired' WHERE id = $attempt_id`
       - `COMMIT` perubahan status expired lalu kembalikan error kepada pengguna (`Waktu pengerjaan telah habis`).
     - Ambil seluruh soal assessment dan opsi benarnya dari `questions` JOIN `question_options`.
     - Validasi seluruh jawaban yang dikirim peserta (`selected_option_id` tidak duplikat per soal dan benar-benar milik `question_id` — juga dijaga oleh composite FK `(selected_option_id, question_id)`).
     - Hitung di Go dalam transaksi:
       - `max_score = SUM(question.points)`
       - Untuk setiap soal: cocokkan `selected_option_id` dengan opsi `is_correct = TRUE` di server; `points_awarded = question.points` jika cocok, selain itu `0`.
       - `INSERT INTO assessment_answers (...)`
       - `percentage = ROUND((score / max_score) * 100, 2)`
       - `passed = (percentage >= assessment.passing_score)`
     - `UPDATE assessment_attempts SET status = 'submitted', score = $score, max_score = $max_score, percentage = $pct, passed = $passed, submitted_at = NOW() WHERE id = $attempt_id`
     - Jika `passed = TRUE`, panggil fungsi evaluasi kelulusan & penerbitan sertifikat (Alur #7) di dalam transaksi yang sama!
  2. `COMMIT`.
  3. Jika sertifikat baru diterbitkan di langkah 1, jalankan render PDF di luar transaksi (lihat Alur #7).

---

## 7. Evaluasi Kebijakan Kelulusan & Penerbitan Sertifikat Idempoten

- **Tujuan:** Memeriksa seluruh syarat kelulusan course secara konsisten, menerbitkan maksimal 1 sertifikat per enrollment, dan memisahkan pembuatan PDF agar aman terhadap kegagalan render.
- **Langkah Eksekusi:**
  1. **Dalam Transaksi (`BEGIN` — boleh merupakan bagian dari transaksi submit kuis atau transaksi selesai lesson):**
     - Kunci enrollment: `SELECT e.id, e.user_id, e.course_id, e.schedule_id, e.status FROM enrollments e WHERE e.id = $enrollment_id FOR UPDATE`
     - Jika `e.status = 'dropped'` → hentikan tanpa error.
     - Cek sertifikat eksisting: `SELECT id FROM certificates WHERE enrollment_id = $enrollment_id`. Jika sudah ada → **idempoten, langsung selesai**.
     - Baca konfigurasi course: `require_mandatory_lessons`, `require_assessments`, `min_assessment_score`, `require_attendance`.
     - **Evaluasi Syarat 1 (`require_mandatory_lessons`):**
       - Hitung pelajaran wajib yang `is_published = TRUE` pada modul yang `is_published = TRUE`.
       - Pastikan semuanya memiliki baris `lesson_progress` berstatus `'completed'` untuk `enrollment_id`. Jika belum lengkap → keluar (belum lulus).
     - **Evaluasi Syarat 2 (`require_assessments` / `min_assessment_score`):**
       - Untuk setiap assessment course yang `is_published = TRUE` dan `is_required = TRUE`:
         - Ambil attempt `submitted` terbaik (`MAX(percentage)`) milik `enrollment_id`.
         - Harus ada minimal 1 attempt dengan `passed = TRUE`.
         - Jika `courses.min_assessment_score IS NOT NULL`, nilai rata-rata dari skor terbaik tiap required assessment harus `>= min_assessment_score`.
     - **Evaluasi Syarat 3 (`require_attendance`):**
       - Jika `TRUE`: pastikan ada record `schedule_attendances` untuk `enrollment_id` dengan `status = 'present'` (jika `e.schedule_id IS NOT NULL`, cocokkan `schedule_id = e.schedule_id`).
     - **Jika seluruh syarat terpenuhi:**
       - `UPDATE enrollments SET status = 'completed', completed_at = COALESCE(completed_at, NOW()), updated_at = NOW() WHERE id = $enrollment_id`
       - Generate nomor sertifikat atomik untuk tahun berjalan `YYYY`:
         ```sql
         INSERT INTO certificate_sequences (year, last_number, updated_at)
         VALUES ($year, 1, NOW())
         ON CONFLICT (year) DO UPDATE
           SET last_number = certificate_sequences.last_number + 1,
               updated_at = NOW()
         RETURNING last_number;
         ```
       - Format `certificate_number` dari `system_settings` (`certificate_number_prefix`, default `INP/CERT`) → `INP/CERT/2026/00001`.
       - Generate token verifikasi (32 byte `crypto/rand`, encoded hex 64 karakter); yang disimpan hanya hash SHA-256-nya di `verification_token_hash` (migration `00008`), plaintext hanya pada link/QR terbit.
       - Ambil snapshot `users.full_name`, `users.organization_name`, `courses.title`, serta `certificate_signatory_name` & `certificate_signatory_title` dari `system_settings`.
       - `INSERT INTO certificates (...) VALUES (..., status = 'active', pdf_status = 'pending', ...) ON CONFLICT (enrollment_id) DO NOTHING RETURNING id`
       - `INSERT INTO audit_logs` (`certificate.issued`).
  2. `COMMIT` transaksi.
  3. **Di Luar Transaksi DB (Render PDF & Penanganan Retry):**
     - Jika baris sertifikat baru dibuat (`pdf_status = 'pending'`):
       - Render file PDF + QR code ke direktori storage dengan `storage_key` baru.
       - **Jika render berhasil:** `UPDATE certificates SET pdf_status = 'generated', pdf_storage_key = $key, pdf_error = '' WHERE id = $cert_id`.
       - **Jika render gagal:** `UPDATE certificates SET pdf_status = 'failed', pdf_error = $err WHERE id = $cert_id` dan catat error di `slog`. Sertifikat **tetap sah (`status = 'active'`)** dan dapat di-retry oleh admin/sistem melalui endpoint retry PDF secara idempoten (jika retry berhasil, `pdf_status` berubah menjadi `'generated'`).

---

## 8. Pencabutan Sertifikat (*Certificate Revocation*)

- **Tujuan:** Mencabut keabsahan sertifikat sambil mempertahankan catatan sejarah dan alasan pencabutan untuk audit serta halaman verifikasi publik.
- **Langkah Eksekusi:**
  1. Otorisasi: hanya `super_admin` atau `learning_admin`.
  2. Validasi alasan pencabutan (`revocation_reason`) tidak boleh kosong.
  3. Mulai transaksi (`BEGIN`):
     - `SELECT id, status FROM certificates WHERE id = $cert_id FOR UPDATE`
     - Jika tidak ditemukan → `404`.
     - Jika `status = 'revoked'` → **Rollback & Tolak** (`Sertifikat sudah berstatus dicabut`).
     - `UPDATE certificates SET status = 'revoked', revoked_at = NOW(), revoked_by = $actor, revocation_reason = $reason WHERE id = $cert_id`
     - `INSERT INTO audit_logs` (`certificate.revoked`, metadata menyertakan `certificate_number` dan `reason`).
  4. `COMMIT`.
- **Perilaku Verifikasi Publik (`/verify/{token}`):**
  - Token valid + `status = 'active'` → tampilkan status **SAH / VALID** beserta snapshot nama, course, nomor sertifikat, dan tanggal terbit.
  - Token valid + `status = 'revoked'` → tampilkan status **DICABUT / REVOKED**, tanggal pencabutan, dan alasan pencabutan resmi (tanpa membocorkan data internal sensitif).
  - Token tidak ditemukan → tampilkan status **TIDAK DITEMUKAN / TIDAK VALID** (HTTP 404 atau pesan aman tanpa info enumerasi).

---

## 9. API Internal Read-Only & Otorisasi Service-Level

- API `/api/v1` (ADR-011) **tidak menulis apa pun**: tidak ada transaksi baru, tidak ada audit write untuk baca biasa (kecuali aksi baca sensitif yang memang diaudit di web, mis. ekspor/unduh), dan seluruh query memakai aturan audience/enrollment yang sama dengan web. Link meeting jadwal hanya keluar untuk enrolled/admin.
- Mutasi pengelolaan kursus (modul, pelajaran, materi, asesmen, jadwal, absensi) memeriksa ulang hak kelola (`CanManageCourse`: admin aktif, atau instruktur aktif yang masih ditugaskan) **di dalam transaksi mutasi untuk semua aktor**, menutup race check-then-act handler vs pencabutan penugasan instruktur. Mutasi metadata/status kursus, penugasan instruktur, status enrollment, dan penerbitan/retry/pencabutan sertifikat manual memeriksa role admin aktif di level service.
- Aksi sensitif — perubahan `system_settings`, reset password oleh admin, pencabutan sertifikat — mewajibkan **re-auth kata sandi aktor di level service** (parameter wajib, bukan opsional handler); sesi admin yang dibajak saja tidak cukup.
