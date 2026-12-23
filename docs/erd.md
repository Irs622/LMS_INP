# Entity Relationship Diagram (ERD) & Spesifikasi Skema Database — INPARTNER LMS

Dokumen ini merupakan spesifikasi final skema PostgreSQL untuk **INPARTNER LMS** (**24 tabel**: 18 entitas inti PRD + 6 tabel pendukung teknis, termasuk `assessment_answer_drafts` dari migration `00004`; skema saat ini sampai migration `00013` (indeks performa), mencakup `audit_logs.hash_version`, trigger `TRUNCATE` append-only, constraint `chk_assessment_attempts_score_range`, `chk_sessions_expiry_after_creation`, dan `users.avatar_storage_key`). Seluruh PK menggunakan `BIGINT GENERATED ALWAYS AS IDENTITY` kecuali tabel lookup/konfigurasi dengan primary key alami (`certificate_sequences.year`, `system_settings.key`, serta composite PK pada `user_roles` dan `course_instructors`).

---

## 1. Pemetaan Entitas PRD ke Tabel Database

| # | Entitas PRD / Kebutuhan | Tabel Database | Keterangan |
|---|---|---|---|
| 1 | `users` | `users` | Akun pengguna (`internal`/`external`, status terpisah) |
| 2 | `roles` | `roles` | 4 role tetap RBAC (`super_admin`, `learning_admin`, `instructor`, `learner`) |
| 3 | `user_roles` | `user_roles` | Relasi many-to-many user ↔ role |
| 4 | `registration_requests` | `registration_requests` | Antrean & histori persetujuan registrasi eksternal |
| 5 | `courses` | `courses` | Katalog, konfigurasi akses, dan kebijakan kelulusan course |
| 6 | `course_instructors` | `course_instructors` | Penugasan instruktur ke course |
| 7 | `course_modules` | `course_modules` | Bab/modul terurut dalam course |
| 8 | `lessons` | `lessons` | Pelajaran dalam modul (`article`, `video_embed`, `document`, `mixed`) |
| 9 | `training_schedules` | `training_schedules` | Jadwal pelatihan (`online`, `onsite`, `hybrid`) |
| 10 | `enrollments` | `enrollments` | Pendaftaran peserta per course (`UNIQUE(user_id, course_id)`) |
| 11 | `lesson_progress` | `lesson_progress` | Status kemajuan belajar per pelajaran dalam enrollment |
| 12 | `assessments` | `assessments` | Konfigurasi kuis/evaluasi per course |
| 13 | `questions` | `questions` | Bank soal per assessment (`single_choice`, `true_false`) |
| 14 | `question_options` | `question_options` | Opsi jawaban + flag `is_correct` (terisolasi dari peserta) |
| 15 | `assessment_attempts` | `assessment_attempts` | Percobaan pengerjaan kuis beserta skor & batas waktu |
| 16 | `assessment_answers` | `assessment_answers` | Jawaban peserta per soal dalam sebuah attempt |
| 17 | `certificates` | `certificates` | Sertifikat terbit, token verifikasi, status PDF, pencabutan |
| 18 | `audit_logs` | `audit_logs` | Jejak audit operasi administratif & keamanan |
| +1 | *Session State (Tanpa Redis)* | `sessions` | Token hash session login HTTP dengan pencabutan instan |
| +2 | *Lampiran Dokumen Pelajaran* | `lesson_materials` | Metadata file dokumen/gambar terunggah per pelajaran |
| +3 | *Absensi Sesi Pelatihan* | `schedule_attendances` | Pencatatan kehadiran peserta (`present`, `absent`, `excused`) |
| +4 | *Penomoran Sertifikat Tahunan* | `certificate_sequences` | Counter tahunan bebas race condition (`INP/CERT/YYYY/00001`) |
| +5 | *Konfigurasi Aplikasi* | `system_settings` | Nama organisasi, prefix nomor sertifikat, penandatangan, batas upload |
| +6 | *Autosave Jawaban Asesmen* | `assessment_answer_drafts` | Draft jawaban per attempt+soal, di-grading server saat submit/auto-submit expiry (migration `00004`) |

---

## 2. Diagram ERD

```mermaid
erDiagram
    users ||--o{ sessions : has
    users ||--o{ user_roles : assigned
    roles ||--o{ user_roles : grants
    users ||--o{ registration_requests : submits
    users ||--o{ registration_requests : reviews
    users ||--o{ course_instructors : teaches
    courses ||--o{ course_instructors : assigned_to
    courses ||--o{ course_modules : contains
    course_modules ||--o{ lessons : contains
    lessons ||--o{ lesson_materials : attaches
    courses ||--o{ training_schedules : schedules
    users ||--o{ enrollments : enrolls
    courses ||--o{ enrollments : receives
    training_schedules |o--o{ enrollments : optional_schedule
    enrollments ||--o{ lesson_progress : tracks
    lessons ||--o{ lesson_progress : tracked_in
    training_schedules ||--o{ schedule_attendances : records
    enrollments ||--o{ schedule_attendances : attends
    courses ||--o{ assessments : defines
    course_modules |o--o{ assessments : optional_module
    assessments ||--o{ questions : contains
    questions ||--o{ question_options : offers
    enrollments ||--o{ assessment_attempts : attempts
    assessments ||--o{ assessment_attempts : attempted_in
    assessment_attempts ||--o{ assessment_answers : records
    questions ||--o{ assessment_answers : answered_by
    question_options ||--o{ assessment_answers : selected_option
    enrollments ||--o| certificates : earns
    users ||--o{ audit_logs : performs
    users ||--o{ system_settings : updates

    users {
        bigint id PK
        text email UK
        text password_hash
        text full_name
        text category
        text status
        text organization_name
        text phone
        text avatar_storage_key
        boolean must_change_password
        bigint created_by FK
        timestamptz created_at
        timestamptz updated_at
    }

    sessions {
        bigint id PK
        bigint user_id FK
        text token_hash UK
        timestamptz last_seen_at
        text ip_address
        text user_agent
        timestamptz expires_at
        timestamptz revoked_at
        timestamptz created_at
    }

    roles {
        bigint id PK
        text code UK
        text name
        text description
        timestamptz created_at
    }

    user_roles {
        bigint user_id PK,FK
        bigint role_id PK,FK
        bigint assigned_by FK
        timestamptz assigned_at
    }

    registration_requests {
        bigint id PK
        bigint user_id FK
        text status
        text applicant_notes
        bigint reviewed_by FK
        timestamptz reviewed_at
        text review_notes
        timestamptz created_at
        timestamptz updated_at
    }

    courses {
        bigint id PK
        text code UK
        text slug UK
        text title
        text summary
        text description
        text thumbnail_storage_key
        text status
        text audience
        text enrollment_mode
        boolean require_mandatory_lessons
        boolean require_assessments
        numeric min_assessment_score
        boolean require_attendance
        bigint created_by FK
        timestamptz created_at
        timestamptz updated_at
    }

    course_instructors {
        bigint course_id PK,FK
        bigint user_id PK,FK
        bigint assigned_by FK
        timestamptz assigned_at
    }

    course_modules {
        bigint id PK
        bigint course_id FK
        text title
        text description
        int sort_order
        boolean is_published
        timestamptz created_at
        timestamptz updated_at
    }

    lessons {
        bigint id PK
        bigint module_id FK
        text title
        text content_type
        text body_markdown
        text video_url
        text external_url
        int sort_order
        boolean is_mandatory
        boolean is_published
        timestamptz created_at
        timestamptz updated_at
    }

    lesson_materials {
        bigint id PK
        bigint lesson_id FK
        text title
        text original_filename
        text storage_key UK
        text mime_type
        bigint size_bytes
        bigint uploaded_by FK
        timestamptz created_at
    }

    training_schedules {
        bigint id PK
        bigint course_id FK
        bigint instructor_id FK
        text title
        text delivery_mode
        text location_or_link
        timestamptz starts_at
        timestamptz ends_at
        int capacity
        text status
        bigint created_by FK
        timestamptz created_at
        timestamptz updated_at
    }

    enrollments {
        bigint id PK
        bigint user_id FK
        bigint course_id FK
        bigint schedule_id FK
        text status
        bigint enrolled_by FK
        timestamptz enrolled_at
        timestamptz completed_at
        timestamptz updated_at
    }

    lesson_progress {
        bigint id PK
        bigint enrollment_id FK
        bigint lesson_id FK
        text status
        timestamptz completed_at
        timestamptz updated_at
    }

    schedule_attendances {
        bigint id PK
        bigint schedule_id FK
        bigint enrollment_id FK
        text status
        text notes
        bigint marked_by FK
        timestamptz marked_at
        timestamptz updated_at
    }

    assessments {
        bigint id PK
        bigint course_id FK
        bigint module_id FK
        text title
        text description
        boolean is_required
        int time_limit_minutes
        int max_attempts
        numeric passing_score
        boolean is_published
        bigint created_by FK
        timestamptz created_at
        timestamptz updated_at
    }

    questions {
        bigint id PK
        bigint assessment_id FK
        text question_type
        text prompt
        numeric points
        int sort_order
        timestamptz created_at
        timestamptz updated_at
    }

    question_options {
        bigint id PK
        bigint question_id FK
        text option_text
        boolean is_correct
        int sort_order
    }

    assessment_attempts {
        bigint id PK
        bigint assessment_id FK
        bigint enrollment_id FK
        int attempt_number
        text status
        numeric score
        numeric max_score
        numeric percentage
        boolean passed
        timestamptz started_at
        timestamptz expires_at
        timestamptz submitted_at
    }

    assessment_answers {
        bigint id PK
        bigint attempt_id FK
        bigint question_id FK
        bigint selected_option_id FK
        boolean is_correct
        numeric points_awarded
        timestamptz created_at
    }

    certificate_sequences {
        int year PK
        int last_number
        timestamptz updated_at
    }

    certificates {
        bigint id PK
        bigint enrollment_id UK,FK
        text certificate_number UK
        text verification_token_hash UK
        text recipient_name_snapshot
        text recipient_org_snapshot
        text course_title_snapshot
        text signatory_name_snapshot
        text signatory_title_snapshot
        text status
        text pdf_status
        text pdf_storage_key
        text pdf_error
        timestamptz issued_at
        bigint issued_by FK
        timestamptz revoked_at
        bigint revoked_by FK
        text revocation_reason
    }

    audit_logs {
        bigint id PK
        bigint actor_user_id FK
        text action
        text entity_type
        bigint entity_id
        jsonb metadata
        text ip_address
        timestamptz created_at
    }

    system_settings {
        text key PK
        text value
        text description
        bigint updated_by FK
        timestamptz updated_at
    }
```

---

## 3. Spesifikasi Detail Tabel, Constraint & Indeks

### 3.1 `users`
- **PK:** `id BIGINT GENERATED ALWAYS AS IDENTITY`
- **Kolom:**
  - `email TEXT NOT NULL UNIQUE` — `CHECK (email = LOWER(BTRIM(email)) AND email <> '')`
  - `password_hash TEXT NOT NULL` — Argon2id PHC string
  - `full_name TEXT NOT NULL` — `CHECK (BTRIM(full_name) <> '')`
  - `category TEXT NOT NULL` — `CHECK (category IN ('internal', 'external'))`
  - `status TEXT NOT NULL DEFAULT 'inactive'` — `CHECK (status IN ('active', 'inactive', 'suspended'))`
  - `organization_name TEXT NOT NULL DEFAULT ''`
  - `phone TEXT NOT NULL DEFAULT ''`
  - `avatar_storage_key TEXT NOT NULL DEFAULT ''` (migration `00012`)
  - `must_change_password BOOLEAN NOT NULL DEFAULT FALSE`
  - `created_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL` (NULL untuk registrasi mandiri atau seed awal; mempertahankan catatan pembuat tanpa memblokir penghapusan/arsip admin)
  - `created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - `updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
- **Indeks:** `idx_users_status_category (status, category)` untuk filter halaman User Management Admin.

### 3.2 `sessions`
- **PK:** `id BIGINT GENERATED ALWAYS AS IDENTITY`
- **Kolom:**
  - `user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE`
  - `token_hash TEXT NOT NULL UNIQUE` — SHA-256 hex (64 karakter)
  - `last_seen_at TIMESTAMPTZ NOT NULL DEFAULT NOW()` — idle timeout sesi (migration `00008`); token CSRF diturunkan dari token sesi dan tidak disimpan (migration `00007`, kolom lama sudah tidak dipakai)
  - `ip_address TEXT NOT NULL DEFAULT ''`
  - `user_agent TEXT NOT NULL DEFAULT ''`
  - `expires_at TIMESTAMPTZ NOT NULL`
  - `revoked_at TIMESTAMPTZ NULL`
  - `created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
- **Indeks:**
  - `idx_sessions_user_active (user_id) WHERE revoked_at IS NULL` — mempercepat pencabutan seluruh session aktif saat user di-suspend atau ganti password.
  - `idx_sessions_expires_at (expires_at)` — pembersihan periodik session kadaluarsa.

### 3.3 `roles` & `user_roles`
- **`roles`:**
  - `id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY`
  - `code TEXT NOT NULL UNIQUE` — `CHECK (code IN ('super_admin', 'learning_admin', 'instructor', 'learner'))`
  - `name TEXT NOT NULL`
  - `description TEXT NOT NULL DEFAULT ''`
  - `created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
- **`user_roles`:**
  - `user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE`
  - `role_id BIGINT NOT NULL REFERENCES roles(id) ON DELETE RESTRICT`
  - `assigned_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL`
  - `assigned_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - `PRIMARY KEY (user_id, role_id)`
  - **Indeks:** `idx_user_roles_role_id (role_id)` untuk daftar user berdasarkan role.

### 3.4 `registration_requests`
- **PK:** `id BIGINT GENERATED ALWAYS AS IDENTITY`
- **Kolom:**
  - `user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE RESTRICT` (histori persetujuan wajib terjaga)
  - `status TEXT NOT NULL DEFAULT 'pending'` — `CHECK (status IN ('pending', 'approved', 'rejected'))`
  - `applicant_notes TEXT NOT NULL DEFAULT ''`
  - `reviewed_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL`
  - `reviewed_at TIMESTAMPTZ NULL`
  - `review_notes TEXT NOT NULL DEFAULT ''`
  - `is_reapplication BOOLEAN NOT NULL DEFAULT FALSE` + `pending_full_name`/`pending_organization_name`/`pending_phone`/`pending_password_hash TEXT NOT NULL DEFAULT ''` — data daftar ulang yang di-stage (migration `00003`); akun lama tidak ditimpa sebelum approval
  - `created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - `updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
- **Constraint Konsistensi:**
  - `CHECK ((status = 'pending' AND reviewed_at IS NULL) OR (status IN ('approved', 'rejected') AND reviewed_at IS NOT NULL))`
- **Indeks:**
  - `uq_registration_requests_one_pending_per_user UNIQUE (user_id) WHERE status = 'pending'` — mencegah dua antrean pending bersamaan sekaligus mengizinkan user yang ditolak mendaftar ulang.
  - `idx_registration_requests_status_created (status, created_at DESC)` — antrean approval admin.

### 3.5 `courses` & `course_instructors`
- **`courses`:**
  - `id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY`
  - `code TEXT NOT NULL UNIQUE` — `CHECK (BTRIM(code) <> '')`
  - `slug TEXT NOT NULL UNIQUE` — `CHECK (slug = LOWER(BTRIM(slug)) AND slug <> '')`
  - `title TEXT NOT NULL` — `CHECK (BTRIM(title) <> '')`
  - `summary TEXT NOT NULL DEFAULT ''`
  - `description TEXT NOT NULL DEFAULT ''`
  - `thumbnail_storage_key TEXT NULL`
  - `status TEXT NOT NULL DEFAULT 'draft'` — `CHECK (status IN ('draft', 'published', 'archived'))`
  - `audience TEXT NOT NULL DEFAULT 'all'` — `CHECK (audience IN ('all', 'internal_only'))`
  - `enrollment_mode TEXT NOT NULL DEFAULT 'admin_only'` — `CHECK (enrollment_mode IN ('admin_only', 'self_enroll'))`
  - `require_mandatory_lessons BOOLEAN NOT NULL DEFAULT TRUE`
  - `require_assessments BOOLEAN NOT NULL DEFAULT TRUE`
  - `min_assessment_score NUMERIC(5,2) NULL` — `CHECK (min_assessment_score IS NULL OR (min_assessment_score >= 0 AND min_assessment_score <= 100))`
  - `require_attendance BOOLEAN NOT NULL DEFAULT FALSE`
  - `created_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL`
  - `created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - `updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - **Indeks:** `idx_courses_status_audience (status, audience)` untuk katalog publik & portal internal.
- **`course_instructors`:**
  - `course_id BIGINT NOT NULL REFERENCES courses(id) ON DELETE CASCADE`
  - `user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE RESTRICT`
  - `assigned_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL`
  - `assigned_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - `PRIMARY KEY (course_id, user_id)`
  - **Indeks:** `idx_course_instructors_user_id (user_id)` untuk daftar *Assigned Courses* milik instruktur.

### 3.6 `course_modules`, `lessons`, & `lesson_materials`
- **`course_modules`:**
  - `id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY`
  - `course_id BIGINT NOT NULL REFERENCES courses(id) ON DELETE CASCADE`
  - `title TEXT NOT NULL` — `CHECK (BTRIM(title) <> '')`
  - `description TEXT NOT NULL DEFAULT ''`
  - `sort_order INT NOT NULL` — `CHECK (sort_order > 0)`
  - `is_published BOOLEAN NOT NULL DEFAULT TRUE`
  - `created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - `updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - **Indeks:** `idx_course_modules_course_sort (course_id, sort_order)`.
- **`lessons`:**
  - `id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY`
  - `module_id BIGINT NOT NULL` + `course_id BIGINT NOT NULL` — composite FK `(module_id, course_id) REFERENCES course_modules(id, course_id) ON DELETE CASCADE` dan `UNIQUE (id, course_id)` (migration `00010`), sehingga pelajaran tidak mungkin tercatat di course yang salah
  - `title TEXT NOT NULL` — `CHECK (BTRIM(title) <> '')`
  - `content_type TEXT NOT NULL` — `CHECK (content_type IN ('article', 'video_embed', 'document', 'link', 'mixed'))`
  - `body_markdown TEXT NOT NULL DEFAULT ''`
  - `video_url TEXT NOT NULL DEFAULT ''`
  - `external_url TEXT NOT NULL DEFAULT ''`
  - `sort_order INT NOT NULL` — `CHECK (sort_order > 0)`
  - `is_mandatory BOOLEAN NOT NULL DEFAULT TRUE`
  - `is_published BOOLEAN NOT NULL DEFAULT TRUE`
  - `created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - `updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - **Indeks:** `idx_lessons_module_sort (module_id, sort_order)`.
- **`lesson_materials`:**
  - `id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY`
  - `lesson_id BIGINT NOT NULL REFERENCES lessons(id) ON DELETE CASCADE`
  - `title TEXT NOT NULL` — `CHECK (BTRIM(title) <> '')`
  - `original_filename TEXT NOT NULL`
  - `storage_key TEXT NOT NULL UNIQUE`
  - `mime_type TEXT NOT NULL`
  - `size_bytes BIGINT NOT NULL` — `CHECK (size_bytes > 0)`
  - `uploaded_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL`
  - `created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - **Indeks:** `idx_lesson_materials_lesson_id (lesson_id)`.

### 3.7 `training_schedules`, `enrollments`, `lesson_progress`, & `schedule_attendances`
- **`training_schedules`:**
  - `id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY`
  - `course_id BIGINT NOT NULL REFERENCES courses(id) ON DELETE RESTRICT`
  - `instructor_id BIGINT NULL REFERENCES users(id) ON DELETE SET NULL`
  - `title TEXT NOT NULL` — `CHECK (BTRIM(title) <> '')`
  - `delivery_mode TEXT NOT NULL` — `CHECK (delivery_mode IN ('online', 'onsite', 'hybrid'))`
  - `location_or_link TEXT NOT NULL DEFAULT ''`
  - `starts_at TIMESTAMPTZ NOT NULL`
  - `ends_at TIMESTAMPTZ NOT NULL` — `CHECK (ends_at > starts_at)`
  - `capacity INT NULL` — `CHECK (capacity IS NULL OR capacity > 0)`
  - `status TEXT NOT NULL DEFAULT 'scheduled'` — `CHECK (status IN ('scheduled', 'ongoing', 'completed', 'cancelled'))`
  - `created_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL`
  - `created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - `updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - **Unique Constraint Tambahan:** `UNIQUE (id, course_id)` sebagai target composite FK dari `enrollments` sehingga `schedule_id` tidak mungkin berasal dari course yang berbeda.
  - **Indeks:** `idx_training_schedules_course_starts (course_id, starts_at)`.
- **`enrollments`:**
  - `id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY`
  - `user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE RESTRICT`
  - `course_id BIGINT NOT NULL REFERENCES courses(id) ON DELETE RESTRICT`
  - `schedule_id BIGINT NULL`
  - `status TEXT NOT NULL DEFAULT 'active'` — `CHECK (status IN ('active', 'completed', 'dropped'))`
  - `enrolled_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL`
  - `enrolled_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - `completed_at TIMESTAMPTZ NULL`
  - `updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - **Constraints:**
    - `UNIQUE (user_id, course_id)` — mencegah enrollment duplikat untuk course yang sama.
    - `FOREIGN KEY (schedule_id, course_id) REFERENCES training_schedules(id, course_id) ON DELETE RESTRICT` — menjamin konsistensi jadwal & course (ketika `schedule_id IS NULL`, PostgreSQL melewati pemeriksaan FK; ketika terisi, kedua kolom wajib cocok dengan baris di `training_schedules`).
    - `CHECK ((status = 'completed' AND completed_at IS NOT NULL) OR (status IN ('active', 'dropped') AND completed_at IS NULL))`
  - **Indeks:**
    - `idx_enrollments_course_status (course_id, status)` — daftar peserta per course & pengecekan kapasitas.
    - `idx_enrollments_schedule_id (schedule_id) WHERE schedule_id IS NOT NULL` — filter peserta per batch jadwal.
- **`lesson_progress`:**
  - `id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY`
  - `enrollment_id BIGINT NOT NULL` + `lesson_id BIGINT NOT NULL` + `course_id BIGINT NOT NULL` — composite FK `(enrollment_id, course_id) REFERENCES enrollments(id, course_id) ON DELETE CASCADE` dan `(lesson_id, course_id) REFERENCES lessons(id, course_id) ON DELETE RESTRICT` (migration `00010`): progres hanya untuk pelajaran dari course enrollment yang sama
  - `status TEXT NOT NULL DEFAULT 'not_started'` — `CHECK (status IN ('not_started', 'in_progress', 'completed'))`
  - `completed_at TIMESTAMPTZ NULL`
  - `updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - **Constraints:**
    - `UNIQUE (enrollment_id, lesson_id)`
    - `CHECK ((status = 'completed' AND completed_at IS NOT NULL) OR (status IN ('not_started', 'in_progress') AND completed_at IS NULL))`
  - **Indeks:** `idx_lesson_progress_enrollment_status (enrollment_id, status)` — evaluasi kelulusan & persentase progres.
- **`schedule_attendances`:**
  - `id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY`
  - `schedule_id BIGINT NOT NULL` + `enrollment_id BIGINT NOT NULL` + `course_id BIGINT NOT NULL` — composite FK ke `training_schedules(id, course_id)` dan `enrollments(id, course_id)` (migration `00009`): absensi tidak mungkin lintas-course
  - `status TEXT NOT NULL` — `CHECK (status IN ('present', 'absent', 'excused'))`
  - `notes TEXT NOT NULL DEFAULT ''`
  - `marked_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL`
  - `marked_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - `updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - **Constraints:** `UNIQUE (schedule_id, enrollment_id)`
  - **Indeks:** `idx_schedule_attendances_enrollment_status (enrollment_id, status)`.

### 3.8 `assessments`, `questions`, `question_options`, `assessment_attempts`, `assessment_answers`, & `assessment_answer_drafts`
- **`assessments`:**
  - `id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY`
  - `course_id BIGINT NOT NULL REFERENCES courses(id) ON DELETE RESTRICT`
  - `module_id BIGINT NULL` — composite FK `(module_id, course_id) REFERENCES course_modules(id, course_id) ON DELETE SET NULL (module_id)` (migration `00009`); `UNIQUE (id, course_id)`
  - `title TEXT NOT NULL` — `CHECK (BTRIM(title) <> '')`
  - `description TEXT NOT NULL DEFAULT ''`
  - `is_required BOOLEAN NOT NULL DEFAULT TRUE`
  - `time_limit_minutes INT NOT NULL` — `CHECK (time_limit_minutes > 0)`
  - `max_attempts INT NOT NULL DEFAULT 3` — `CHECK (max_attempts > 0)`
  - `passing_score NUMERIC(5,2) NOT NULL DEFAULT 70.00` — `CHECK (passing_score >= 0 AND passing_score <= 100)`
  - `is_published BOOLEAN NOT NULL DEFAULT FALSE`
  - `created_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL`
  - `created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - `updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - **Indeks:** `idx_assessments_course_published (course_id, is_published)`.
- **`questions`:**
  - `id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY`
  - `assessment_id BIGINT NOT NULL REFERENCES assessments(id) ON DELETE CASCADE`
  - `question_type TEXT NOT NULL` — `CHECK (question_type IN ('single_choice', 'true_false'))`
  - `prompt TEXT NOT NULL` — `CHECK (BTRIM(prompt) <> '')`
  - `points NUMERIC(6,2) NOT NULL DEFAULT 1.00` — `CHECK (points > 0)`
  - `sort_order INT NOT NULL` — `CHECK (sort_order > 0)`
  - `created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - `updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - **Indeks:** `idx_questions_assessment_sort (assessment_id, sort_order)`.
- **`question_options`:**
  - `id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY`
  - `question_id BIGINT NOT NULL REFERENCES questions(id) ON DELETE CASCADE`
  - `option_text TEXT NOT NULL` — `CHECK (BTRIM(option_text) <> '')`
  - `is_correct BOOLEAN NOT NULL DEFAULT FALSE`
  - `sort_order INT NOT NULL` — `CHECK (sort_order > 0)`
  - **Constraints & Indeks:**
    - `UNIQUE (id, question_id)` — target composite FK dari `assessment_answers` agar opsi yang dipilih pasti milik soal yang bersangkutan.
    - `uq_question_options_one_correct_per_question UNIQUE (question_id) WHERE is_correct = TRUE` — menjamin setiap soal memiliki maksimal 1 kunci jawaban benar (minimal 1 divalidasi sebelum assessment dapat di-publish).
    - `idx_question_options_question_sort (question_id, sort_order)`.
- **`assessment_attempts`:**
  - `id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY`
  - `assessment_id BIGINT NOT NULL` + `enrollment_id BIGINT NOT NULL` + `course_id BIGINT NOT NULL` — composite FK `(assessment_id, course_id) REFERENCES assessments(id, course_id)` dan `(enrollment_id, course_id) REFERENCES enrollments(id, course_id)` (migration `00009`); `UNIQUE (id, assessment_id)` (migration `00010`)
  - `attempt_number INT NOT NULL` — `CHECK (attempt_number > 0)`
  - `status TEXT NOT NULL DEFAULT 'in_progress'` — `CHECK (status IN ('in_progress', 'submitted', 'expired'))`
  - `score NUMERIC(8,2) NULL`
  - `max_score NUMERIC(8,2) NULL`
  - `percentage NUMERIC(5,2) NULL` — `CHECK (percentage IS NULL OR (percentage >= 0 AND percentage <= 100))`
  - `passed BOOLEAN NULL`
  - `started_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - `expires_at TIMESTAMPTZ NOT NULL` — `CHECK (expires_at > started_at)`
  - `submitted_at TIMESTAMPTZ NULL`
  - **Constraints & Indeks:**
    - `UNIQUE (assessment_id, enrollment_id, attempt_number)`
    - `uq_assessment_attempts_one_in_progress UNIQUE (assessment_id, enrollment_id) WHERE status = 'in_progress'` — mencegah peserta membuka dua sesi ujian bersamaan.
    - `CHECK ((status = 'submitted' AND submitted_at IS NOT NULL AND score IS NOT NULL AND max_score IS NOT NULL AND percentage IS NOT NULL AND passed IS NOT NULL) OR (status IN ('in_progress', 'expired')))`
    - `idx_assessment_attempts_enrollment (enrollment_id, assessment_id, attempt_number)`.
- **`assessment_answers`:**
  - `id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY`
  - `attempt_id BIGINT NOT NULL` + `question_id BIGINT NOT NULL` + `assessment_id BIGINT NOT NULL` — composite FK `(attempt_id, assessment_id) REFERENCES assessment_attempts(id, assessment_id) ON DELETE CASCADE` dan `(question_id, assessment_id) REFERENCES questions(id, assessment_id) ON DELETE RESTRICT` (migration `00010`): jawaban tidak mungkin untuk soal asesmen lain
  - `selected_option_id BIGINT NOT NULL`
  - `is_correct BOOLEAN NOT NULL`
  - `points_awarded NUMERIC(6,2) NOT NULL` — `CHECK (points_awarded >= 0)`
  - `created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - **Constraints:**
    - `UNIQUE (attempt_id, question_id)` — mencegah jawaban ganda untuk soal yang sama pada satu attempt.
    - `FOREIGN KEY (selected_option_id, question_id) REFERENCES question_options(id, question_id) ON DELETE RESTRICT`
- **`assessment_answer_drafts`** (migration `00004`, composite FK `00010`):
  - `id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY`
  - `attempt_id` + `question_id` + `assessment_id` dengan composite FK yang sama seperti `assessment_answers`
  - `selected_option_id BIGINT NOT NULL` — composite FK `(selected_option_id, question_id) REFERENCES question_options(id, question_id)`
  - `updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - `UNIQUE (attempt_id, question_id)`; draft dihapus saat attempt di-grading (submit manual maupun auto-submit expiry)

### 3.9 `certificate_sequences` & `certificates`
- **`certificate_sequences`:**
  - `year INT PRIMARY KEY` — `CHECK (year >= 2024 AND year <= 2100)`
  - `last_number INT NOT NULL DEFAULT 0` — `CHECK (last_number >= 0)`
  - `updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
- **`certificates`:**
  - `id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY`
  - `enrollment_id BIGINT NOT NULL UNIQUE REFERENCES enrollments(id) ON DELETE RESTRICT` (1 sertifikat per enrollment di MVP)
  - `certificate_number TEXT NOT NULL UNIQUE`
  - `verification_token_hash TEXT NOT NULL UNIQUE` — SHA-256 hex token verifikasi (migration `00008`); plaintext token hanya ada pada link/QR yang diterbitkan, tidak di database
  - `recipient_name_snapshot TEXT NOT NULL`
  - `recipient_org_snapshot TEXT NOT NULL DEFAULT ''`
  - `course_title_snapshot TEXT NOT NULL`
  - `signatory_name_snapshot TEXT NOT NULL`
  - `signatory_title_snapshot TEXT NOT NULL`
  - `status TEXT NOT NULL DEFAULT 'active'` — `CHECK (status IN ('active', 'revoked'))`
  - `pdf_status TEXT NOT NULL DEFAULT 'pending'` — `CHECK (pdf_status IN ('pending', 'generated', 'failed'))`
  - `pdf_storage_key TEXT NULL`
  - `pdf_error TEXT NOT NULL DEFAULT ''`
  - `issued_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - `issued_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL` (NULL bila diterbitkan otomatis oleh sistem)
  - `revoked_at TIMESTAMPTZ NULL`
  - `revoked_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL`
  - `revocation_reason TEXT NOT NULL DEFAULT ''`
  - **Constraints:**
    - `CHECK ((status = 'active' AND revoked_at IS NULL) OR (status = 'revoked' AND revoked_at IS NOT NULL AND BTRIM(revocation_reason) <> ''))`
    - `CHECK ((pdf_status = 'generated' AND pdf_storage_key IS NOT NULL AND BTRIM(pdf_storage_key) <> '') OR (pdf_status IN ('pending', 'failed')))`
  - **Indeks:**
    - `idx_certificates_pdf_retry (pdf_status, issued_at) WHERE pdf_status = 'failed'` — mempercepat daftar/retry PDF gagal.
    - `idx_certificates_status_issued (status, issued_at DESC)` — manajemen sertifikat admin.

### 3.10 `audit_logs` & `system_settings`
- **`audit_logs`:**
  - `id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY`
  - `actor_user_id BIGINT NULL REFERENCES users(id) ON DELETE SET NULL` (NULL untuk aksi publik seperti registrasi eksternal atau gagal login email tak dikenal)
  - `action TEXT NOT NULL` — `CHECK (BTRIM(action) <> '')`
  - `entity_type TEXT NOT NULL` — `CHECK (BTRIM(entity_type) <> '')`
  - `entity_id BIGINT NULL`
  - `metadata JSONB NOT NULL DEFAULT '{}'::jsonb`
  - `ip_address TEXT NOT NULL DEFAULT ''`
  - `prev_hash`/`entry_hash TEXT NOT NULL DEFAULT ''` — rantai hash append-only (migration `00008`)
  - `created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`
  - **Append-only:** trigger menolak UPDATE (kecuali nullifikasi `actor_user_id` via FK saat user dihapus) dan DELETE (migration `00008`+`00010`)
  - **Indeks:**
    - `idx_audit_logs_created_at (created_at DESC)` — tampilan kronologis Audit Logs Admin.
    - `idx_audit_logs_actor (actor_user_id, created_at DESC)` — filter berdasarkan aktor.
    - `idx_audit_logs_entity (entity_type, entity_id, created_at DESC)` — melacak riwayat satu entitas (mis. sertifikat atau registrasi tertentu).
- **`system_settings`:**
  - `key TEXT PRIMARY KEY` — `CHECK (BTRIM(key) <> '')`
  - `value TEXT NOT NULL`
  - `description TEXT NOT NULL DEFAULT ''`
  - `updated_by BIGINT NULL REFERENCES users(id) ON DELETE SET NULL`
  - `updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()`

---

## 4. Kebijakan `ON DELETE` untuk Menjaga Integritas Sejarah

- Data historis bisnis (`enrollments`, `certificates`, `registration_requests`, `assessment_attempts`, `training_schedules`, `courses`, `users`) menggunakan `ON DELETE RESTRICT` pada relasi inti agar entitas yang sudah memiliki jejak pembelajaran atau sertifikat tidak terhapus secara tidak sengaja (gunakan status `archived` / `suspended` / `dropped` sebagai gantinya).
- Data struktural anak sebelum transaksi pembelajaran (`course_modules` → `lessons` → `lesson_materials`, `questions` → `question_options`) menggunakan `ON DELETE CASCADE` selama belum terkunci oleh record riwayat (`lesson_progress` dan `assessment_answers` memblokir penghapusan pelajaran/soal yang sudah dikerjakan dengan `ON DELETE RESTRICT`).
- Referensi aktor administratif (`created_by`, `reviewed_by`, `assigned_by`, `revoked_by`, `actor_user_id`) menggunakan `ON DELETE SET NULL` agar riwayat tidak ikut hilang bila suatu akun admin dibersihkan di lingkungan uji. Khusus `audit_logs`, barisnya sendiri tidak pernah dapat di-DELETE (trigger `00010`); yang berubah hanya `actor_user_id` menjadi NULL.
- Integritas lintas-course/lintas-asesmen ditegakkan composite FK (migration `00009`–`00010`), bukan hanya validasi aplikasi: modul↔asesmen, attempt↔enrollment, absensi↔jadwal/enrollment, pelajaran↔modul, progres↔enrollment/pelajaran, dan jawaban/draft↔attempt/soal semuanya berbagi kolom course/assessment yang sama.
