PRODUCT REQUIREMENTS DOCUMENT (PRD)
INPARTNER LEARNING MANAGEMENT SYSTEM (LMS)
Versi: 1.1
Status: Terimplementasi (Phase 1–6), diperkeras Batch 1–5, API internal read-only (ADR-011), dan perbaikan analisis-2 Batch 1–4; belum go-live production — restore drill di VPS target adalah gate terakhir (ADR-002)
Organisasi: PT Inpartner Optima Integra
Produk: INPARTNER LMS
Platform: Web Application
Target Pengguna Awal: Kurang dari 50 pengguna
Target Infrastruktur: Single VPS
Anggaran Infrastruktur: Maksimal Rp150.000/bulan

1. Executive Summary
INPARTNER Learning Management System (LMS) merupakan platform pembelajaran berbasis web yang dikembangkan untuk mendukung pengelolaan program pelatihan internal dan eksternal PT Inpartner Optima Integra.
Platform ini dikembangkan sebagai evolusi dari portal pembelajaran INPARTNER Academy yang sebelumnya menggunakan Google Sites. Sistem baru akan menyediakan pengelolaan pengguna, kursus, materi pembelajaran, jadwal pelatihan, enrollment, asesmen, progres pembelajaran, dan penerbitan sertifikat secara terintegrasi.
INPARTNER LMS dirancang menggunakan pendekatan modular monolith agar pengembangan dan pemeliharaan sistem tetap sederhana, efisien, dan sesuai dengan skala operasional awal.
Sistem akan mendukung dua kategori pengguna, yaitu pengguna internal dan eksternal. Registrasi pengguna eksternal memerlukan persetujuan administrator sebelum akun dapat digunakan. Sertifikat diterbitkan secara otomatis ketika peserta memenuhi persyaratan penyelesaian kursus.
1.1 Product Vision
Menjadi platform pembelajaran terintegrasi yang memudahkan INPARTNER dalam mengelola program pelatihan, meningkatkan pengalaman belajar peserta, serta memantau efektivitas kegiatan pembelajaran secara terukur.
1.2 Product Objectives
Memusatkan pengelolaan pelatihan internal dan eksternal dalam satu platform.
Mempermudah administrator dalam mengelola pengguna, kursus, materi, dan jadwal.
Menyediakan pengalaman pembelajaran yang mudah diakses melalui browser.
Memungkinkan peserta mengikuti pembelajaran dan asesmen secara terstruktur.
Mengotomatisasi pencatatan progres dan penerbitan sertifikat.
Menyediakan informasi dan laporan yang membantu evaluasi program pelatihan.

2. Background & Problem Statement
2.1 Background
Portal INPARTNER Academy sebelumnya memanfaatkan Google Sites sebagai media penyampaian informasi dan materi pembelajaran.
Portal tersebut menyediakan informasi mengenai pelatihan eksternal, pelatihan internal, jadwal pelatihan, serta berbagai modul pembelajaran seperti:
Marketing Management
Financial Management
Operation Management
MEAL
Artificial Intelligence for Productive Workers
Presentation Skill
Namun, kebutuhan pengelolaan pembelajaran yang lebih terintegrasi memerlukan sistem yang memiliki pengelolaan akun, enrollment, asesmen, pelacakan progres, serta sertifikat dalam satu aplikasi.
2.2 Problem Statement
Permasalahan yang ingin diselesaikan melalui pengembangan INPARTNER LMS meliputi:
Pengelolaan pengguna dan peserta pelatihan belum terpusat dalam satu sistem LMS.
Proses registrasi dan validasi peserta eksternal membutuhkan mekanisme administratif yang terstruktur.
Pengelolaan materi dan kursus membutuhkan struktur yang konsisten.
Pendaftaran peserta terhadap kursus perlu tercatat dan dapat dipantau.
Progres pembelajaran dan hasil asesmen perlu terdokumentasi.
Penerbitan sertifikat perlu dilakukan secara konsisten berdasarkan persyaratan kelulusan.
Administrator membutuhkan informasi untuk memantau pelaksanaan program pelatihan.
2.3 Proposed Solution
Mengembangkan aplikasi LMS berbasis web dengan fitur utama:
Authentication dan Role-Based Access Control.
User Management dan Registration Approval.
Course dan Learning Material Management.
Training Schedule.
Course Enrollment.
Assessment dan Quiz.
Learning Progress Tracking.
Automatic Certificate Generation.
Dashboard dan Reporting.

3. Product Scope
3.1 In Scope (MVP)
Pengembangan tahap pertama mencakup:
Autentikasi pengguna.
Manajemen pengguna internal dan eksternal.
Registrasi eksternal dengan persetujuan administrator.
Role-Based Access Control (RBAC).
Manajemen kursus.
Manajemen modul dan materi pembelajaran.
Manajemen jadwal pelatihan.
Enrollment peserta ke kursus.
Quiz dan assessment.
Pencatatan progres pembelajaran.
Penerbitan sertifikat otomatis.
Verifikasi sertifikat melalui halaman publik.
Dashboard administratif dan peserta.
Laporan dasar aktivitas pembelajaran.
3.2 Out of Scope (MVP)
Fitur berikut tidak menjadi prioritas tahap pertama:
Multi-tenant organization.
Payment gateway dan pembelian kursus.
Live streaming atau video conference terintegrasi.
Native Android dan iOS application.
Gamification kompleks.
AI-powered learning recommendation.
AI chatbot pembelajaran.
Integrasi HRIS.
Integrasi Google Workspace SSO.
Learning analytics tingkat lanjut.
SCORM dan xAPI compatibility.
Offline learning mode.
Microservices architecture.
Fitur tersebut dapat dipertimbangkan setelah kebutuhan operasional dan penggunaan sistem tervalidasi.

4. Target Users & User Roles
4.1 User Categories
INPARTNER LMS menggunakan satu model organisasi (single organization) yang dikelola oleh PT Inpartner Optima Integra.
Pengguna dibagi menjadi:
Internal User
Karyawan atau anggota internal INPARTNER.
Trainer atau instruktur internal.
Administrator sistem.
External User
Peserta pelatihan eksternal.
Mitra atau individu yang mengikuti program pelatihan INPARTNER.
Kategori pengguna tidak secara otomatis menentukan hak akses. Hak akses ditentukan melalui role.
4.2 User Roles
Role
Deskripsi
Super Admin
Memiliki akses penuh terhadap sistem dan konfigurasi utama.
Learning Admin
Mengelola pengguna, kursus, jadwal, enrollment, dan laporan pembelajaran.
Instructor
Mengelola materi dan asesmen pada kursus yang menjadi tanggung jawabnya.
Learner
Mengikuti kursus, mengakses materi, mengerjakan asesmen, dan memperoleh sertifikat.

Seorang pengguna dapat memiliki lebih dari satu role apabila diperlukan, tetapi akses tetap mengikuti prinsip least privilege.
4.3 Role Permission Matrix
Fitur
Super Admin
Learning Admin
Instructor
Learner
System Configuration
Full
No
No
No
User Management
Full
Manage
No
Own Profile
Registration Approval
Full
Manage
No
No
Course Management
Full
Manage
Assigned
View
Material Management
Full
Manage
Assigned
View
Training Schedule
Full
Manage
Assigned
View
Enrollment Management
Full
Manage
View Assigned
Own Enrollment
Assessment Management
Full
Manage
Assigned
Take Assessment
Learning Progress
Full
Manage
Assigned Courses
Own Progress
Certificate
Full
Manage
View Assigned
Own Certificate
Reporting
Full
Manage
Assigned Courses
Own Results

Catatan: Akses Assigned hanya berlaku pada kursus yang ditugaskan kepada instruktur. Hak akses harus diperiksa pada backend, bukan hanya disembunyikan pada tampilan frontend.

5. User Journey & Business Workflow
5.1 External Registration Workflow
Pengguna eksternal membuka halaman registrasi.
Pengguna mengisi data identitas dan kredensial.
Sistem melakukan validasi data dan keunikan email.
Sistem membuat akun dengan status inactive.
Sistem membuat registration request dengan status pending.
Administrator menerima permohonan untuk ditinjau.
Administrator memeriksa informasi pendaftar.
Administrator menyetujui atau menolak permohonan.
Jika disetujui, akun berubah menjadi active.
Jika ditolak, akun tetap tidak aktif dan alasan penolakan dapat dicatat.
Pengguna memperoleh informasi mengenai hasil permohonan.
5.2 Internal User Workflow
Administrator membuat akun internal atau melakukan impor data.
Administrator menetapkan kategori pengguna dan role.
Akun diaktifkan sesuai kebijakan administrasi.
Pengguna dapat login dan mengakses fitur sesuai hak akses.
5.3 Course Management Workflow
Learning Admin membuat kursus.
Admin mengisi informasi kursus.
Admin menentukan kategori, deskripsi, instruktur, dan persyaratan penyelesaian.
Admin membuat modul pembelajaran.
Admin menambahkan materi pada setiap modul.
Admin mengatur jadwal pelatihan jika diperlukan.
Kursus dipublikasikan.
Peserta dapat melihat kursus yang tersedia.
Status kursus minimal:
draft
published
archived
5.4 Enrollment Workflow
Peserta login ke sistem.
Peserta melihat daftar kursus yang tersedia.
Peserta memilih kursus.
Sistem memeriksa kelayakan pendaftaran.
Sistem membuat enrollment.
Peserta dapat mengakses materi sesuai status enrollment.
Progres pembelajaran tercatat pada enrollment tersebut.
Enrollment merupakan proses terpisah dari persetujuan registrasi akun. Akun yang aktif tidak otomatis terdaftar pada seluruh kursus.
5.5 Learning Workflow
Peserta membuka kursus yang telah diikuti.
Peserta mengakses modul pembelajaran.
Peserta membaca materi atau mengakses media pembelajaran.
Sistem mencatat progres penyelesaian.
Peserta mengikuti asesmen.
Sistem memproses jawaban dan nilai.
Sistem memvalidasi persyaratan penyelesaian kursus.
5.6 Automatic Certificate Workflow
Peserta menyelesaikan seluruh materi wajib.
Peserta menyelesaikan asesmen yang diwajibkan.
Sistem memeriksa nilai minimum kelulusan.
Sistem memvalidasi seluruh completion policy.
Enrollment ditandai completed.
Sistem menerbitkan sertifikat secara otomatis.
Sistem menghasilkan dokumen sertifikat.
Peserta dapat melihat dan mengunduh sertifikat.
Pihak lain dapat memverifikasi sertifikat melalui halaman verifikasi publik.
Penerbitan sertifikat harus idempotent. Pemrosesan penyelesaian yang berulang tidak boleh menghasilkan sertifikat ganda.

6. Functional Requirements
6.1 Authentication & Authorization
FR-AUTH-01 Sistem menyediakan login menggunakan email dan password.
FR-AUTH-02 Sistem menyediakan logout.
FR-AUTH-03 Sistem menyediakan mekanisme pengelolaan session yang aman.
FR-AUTH-04 Sistem menyediakan pembatasan akses berbasis role.
FR-AUTH-05 Sistem memvalidasi status akun sebelum memberikan akses ke fitur terproteksi.
FR-AUTH-06 Sistem menyediakan mekanisme reset password.
FR-AUTH-07 Sistem melakukan proteksi terhadap percobaan login berulang.
FR-AUTH-08 Sistem TIDAK mengirim email (tanpa SMTP, sesuai ADR): tidak ada verifikasi email, reset password via email, atau notifikasi email. Akun internal dibuat admin dengan password sementara + `must_change_password`; registrasi eksternal dan daftar ulang diverifikasi identitasnya oleh admin saat approval. Daftar ulang akun yang pernah ditolak di-stage sebagai pengajuan baru dan tidak menimpa akun lama sebelum disetujui admin.
6.2 User Management
FR-USER-01 Administrator dapat membuat akun pengguna internal.
FR-USER-02 Administrator dapat melihat daftar pengguna.
FR-USER-03 Administrator dapat mengubah informasi pengguna.
FR-USER-04 Administrator dapat menetapkan role.
FR-USER-05 Administrator dapat menonaktifkan atau menangguhkan akun.
FR-USER-06 Pengguna dapat melihat dan memperbarui profil sendiri sesuai kebijakan.
FR-USER-07 Sistem membedakan pengguna internal dan eksternal.
6.3 Registration Approval
FR-REG-01 Sistem menyediakan formulir registrasi eksternal.
FR-REG-02 Sistem menyimpan permohonan registrasi dengan status pending.
FR-REG-03 Sistem menyediakan halaman administrasi untuk meninjau permohonan.
FR-REG-04 Administrator dapat menyetujui atau menolak permohonan.
FR-REG-05 Sistem mencatat identitas reviewer, keputusan, waktu, dan catatan.
FR-REG-06 Akun eksternal tidak dapat login sebelum disetujui dan diaktifkan.
FR-REG-07 Sistem menyediakan informasi hasil persetujuan kepada pendaftar.
6.4 Course Management
FR-COURSE-01 Administrator dapat membuat kursus.
FR-COURSE-02 Administrator dapat mengubah informasi kursus.
FR-COURSE-03 Administrator dapat mengarsipkan kursus.
FR-COURSE-04 Sistem mendukung kategori kursus internal dan eksternal.
FR-COURSE-05 Sistem menyediakan informasi judul, deskripsi, thumbnail, instruktur, dan status kursus.
FR-COURSE-06 Sistem mendukung pengaturan persyaratan penyelesaian kursus.
FR-COURSE-07 Sistem membatasi pengelolaan kursus oleh instruktur sesuai penugasan.
6.5 Learning Material Management
FR-MATERIAL-01 Administrator dan instruktur yang berwenang dapat membuat modul.
FR-MATERIAL-02 Pengguna berwenang dapat menambahkan materi pada modul.
FR-MATERIAL-03 Sistem mendukung materi berbentuk teks, tautan, dokumen, dan media eksternal.
FR-MATERIAL-04 Sistem menyediakan pengaturan urutan modul dan materi.
FR-MATERIAL-05 Sistem mencatat status penyelesaian materi.
FR-MATERIAL-06 Sistem membatasi akses materi berdasarkan enrollment dan hak akses.
6.6 Training Schedule
FR-SCHEDULE-01 Administrator dapat membuat jadwal pelatihan.
FR-SCHEDULE-02 Sistem menyimpan tanggal, waktu, lokasi atau tautan pelatihan, dan instruktur.
FR-SCHEDULE-03 Pengguna dapat melihat jadwal sesuai aksesnya.
FR-SCHEDULE-04 Administrator dapat memperbarui dan membatalkan jadwal.
6.7 Enrollment Management
FR-ENROLL-01 Peserta dapat mendaftar ke kursus yang tersedia dan memenuhi persyaratan.
FR-ENROLL-02 Administrator dapat menambahkan peserta ke kursus.
FR-ENROLL-03 Sistem mencegah enrollment ganda yang tidak diizinkan.
FR-ENROLL-04 Sistem mencatat tanggal enrollment.
FR-ENROLL-05 Administrator dapat melihat daftar peserta pada setiap kursus.
FR-ENROLL-06 Sistem membatasi akses pembelajaran berdasarkan status enrollment.
6.8 Assessment & Quiz
FR-ASSESS-01 Instruktur atau administrator dapat membuat asesmen.
FR-ASSESS-02 Sistem mendukung pertanyaan pilihan ganda sebagai tipe soal MVP.
FR-ASSESS-03 Sistem menyimpan pertanyaan, pilihan jawaban, dan kunci jawaban secara aman.
FR-ASSESS-04 Peserta dapat mengerjakan asesmen sesuai jadwal atau aturan kursus.
FR-ASSESS-05 Sistem mencatat percobaan pengerjaan.
FR-ASSESS-06 Sistem menghitung nilai secara otomatis untuk soal objektif.
FR-ASSESS-07 Sistem mendukung nilai minimum kelulusan.
FR-ASSESS-08 Sistem menerapkan batas percobaan dan durasi jika dikonfigurasi.
FR-ASSESS-09 Sistem mencegah pengiriman jawaban ganda dan manipulasi nilai melalui validasi backend.
FR-ASSESS-10 Kunci jawaban tidak boleh dikirimkan ke browser peserta sebelum asesmen selesai.
6.9 Learning Progress
FR-PROGRESS-01 Sistem mencatat progres materi setiap peserta.
FR-PROGRESS-02 Sistem menghitung persentase penyelesaian materi wajib.
FR-PROGRESS-03 Sistem menampilkan progres pada dashboard peserta.
FR-PROGRESS-04 Instruktur dan administrator dapat melihat progres peserta sesuai kewenangan.
FR-PROGRESS-05 Sistem menghubungkan progres materi, hasil asesmen, dan status enrollment.
6.10 Certificate Management
FR-CERT-01 Sistem menerbitkan sertifikat secara otomatis ketika peserta memenuhi completion policy.
FR-CERT-02 Setiap sertifikat memiliki nomor unik.
FR-CERT-03 Setiap sertifikat memiliki token verifikasi yang tidak mudah ditebak.
FR-CERT-04 Peserta dapat mengunduh sertifikat.
FR-CERT-05 Sistem menyediakan halaman verifikasi sertifikat publik.
FR-CERT-06 Sistem mencegah penerbitan sertifikat ganda untuk satu enrollment.
FR-CERT-07 Administrator dapat melihat sertifikat yang diterbitkan.
FR-CERT-08 Sistem mendukung pencabutan sertifikat dengan alasan dan catatan audit.
6.11 Dashboard & Reporting
FR-REPORT-01 Dashboard administrator menampilkan ringkasan pengguna, kursus, enrollment, dan penyelesaian kursus.
FR-REPORT-02 Dashboard peserta menampilkan kursus yang diikuti dan progres pembelajaran.
FR-REPORT-03 Instruktur dapat melihat progres dan hasil asesmen peserta pada kursus yang ditugaskan.
FR-REPORT-04 Administrator dapat melihat laporan enrollment dan penyelesaian kursus.
FR-REPORT-05 Sistem menyediakan filter berdasarkan kursus, periode, dan status.
FR-REPORT-06 Sistem menyediakan ekspor laporan dasar dalam format CSV.

7. Business Rules
ID
Business Rule
BR-01
INPARTNER LMS menggunakan satu organisasi pengelola.
BR-02
Pengguna dikategorikan sebagai internal atau eksternal.
BR-03
Pengguna eksternal wajib melewati approval sebelum akun diaktifkan.
BR-04
Akun yang suspended tidak dapat mengakses fitur terproteksi.
BR-05
Persetujuan akun tidak otomatis membuat enrollment.
BR-06
Enrollment hanya dapat dibuat untuk kursus yang tersedia dan memenuhi persyaratan.
BR-07
Materi yang wajib diselesaikan harus tercatat pada progres peserta.
BR-08
Nilai kelulusan dapat dikonfigurasi per kursus atau asesmen.
BR-09
Sertifikat hanya diterbitkan setelah seluruh completion policy terpenuhi.
BR-10
Satu enrollment hanya dapat memiliki satu sertifikat aktif.
BR-11
Sertifikat yang dicabut harus tetap memiliki riwayat penerbitan.
BR-12
Pengguna hanya dapat melihat data pribadi dan data pembelajaran sesuai hak aksesnya.
BR-13
Seluruh tindakan administratif penting harus tercatat pada audit log.

7.1 Course Completion Policy
Completion policy harus dapat dikonfigurasi per kursus.
Contoh:
Seluruh materi wajib selesai.
Asesmen wajib diselesaikan.
Nilai akhir minimal 75.
Kehadiran memenuhi batas minimum jika kursus memiliki komponen kehadiran.
Sistem tidak boleh mengasumsikan seluruh kursus mempunyai aturan kelulusan yang sama.

8. Database & Data Model
8.1 Database Strategy
Sistem menggunakan PostgreSQL sebagai relational database.
Pendekatan desain:
Normalisasi data untuk mengurangi duplikasi.
Foreign key untuk menjaga integritas relasi.
Unique constraint untuk data yang harus unik.
Check constraint untuk nilai status yang terbatas.
Index pada kolom pencarian dan relasi yang sering digunakan.
Transaction untuk operasi bisnis yang melibatkan beberapa tabel.
8.2 Core Database Entities
Entity
Deskripsi
users
Data identitas dan akun pengguna
roles
Definisi role
user_roles
Relasi pengguna dan role
registration_requests
Permohonan registrasi eksternal
courses
Informasi kursus
course_instructors
Penugasan instruktur
course_modules
Struktur modul kursus
lessons
Materi pembelajaran
training_schedules
Jadwal pelatihan
enrollments
Pendaftaran peserta ke kursus
lesson_progress
Progres materi
assessments
Definisi asesmen
questions
Pertanyaan asesmen
question_options
Pilihan jawaban
assessment_attempts
Percobaan pengerjaan asesmen
assessment_answers
Jawaban peserta
certificates
Sertifikat
audit_logs
Catatan aktivitas penting

8.3 Main Relationships
users memiliki relasi many-to-many dengan roles melalui user_roles.
users memiliki registration requests.
courses memiliki banyak course_modules.
course_modules memiliki banyak lessons.
courses memiliki banyak enrollments.
users memiliki banyak enrollments.
courses memiliki banyak training_schedules.
courses memiliki banyak assessments.
assessments memiliki banyak questions.
questions memiliki banyak question_options.
enrollments memiliki banyak lesson_progress.
users dapat memiliki banyak assessment_attempts.
enrollments memiliki maksimal satu sertifikat aktif.
audit_logs mencatat aktivitas penting pengguna.
8.4 Important Database Constraints
Email pengguna harus unik.
Kombinasi pengguna dan kursus harus unik pada model enrollment MVP.
Nomor sertifikat harus unik.
Verification token harus unik dan tidak mudah ditebak.
Nilai asesmen harus divalidasi pada backend.
Jawaban peserta harus terhubung dengan assessment attempt yang valid.
Enrollment dan penerbitan sertifikat harus konsisten secara transaksional.
Data historis sertifikat tidak boleh hilang ketika sertifikat dicabut.
Catatan: jika kursus nantinya dapat diikuti ulang dalam beberapa angkatan, model enrollment perlu diperluas dengan entitas course_runs atau cohorts. Desain MVP saat ini mengasumsikan satu enrollment per pengguna per kursus.

9. Technical Architecture
9.1 Architecture Pattern
Sistem menggunakan Modular Monolith Architecture.
Seluruh modul bisnis berada dalam satu aplikasi Go. Pemisahan modul dilakukan pada tingkat kode, bukan deployment service.
Keuntungan pendekatan ini:
Deployment sederhana.
Konsumsi resource relatif rendah.
Tidak membutuhkan komunikasi antarmicroservice.
Lebih mudah dikembangkan oleh tim kecil.
Transaksi database lebih mudah dikelola.
9.2 Technology Stack
Layer
Technology
Purpose
Programming Language
Go
Backend application
HTTP Router
Chi
Routing dan middleware
Template Engine
Templ
Server-side HTML rendering
Interaction
HTMX
Dynamic server-driven interactions
Styling
Tailwind CSS
UI styling
UI Components
daisyUI (optional)
Component styling
Database
PostgreSQL
Relational data storage
Database Driver
pgx
PostgreSQL access
Migration
Goose
Database schema migration
Web Server
Nginx
Reverse proxy dan HTTPS
Runtime
Go Binary
Application execution
Deployment
Systemd atau Docker Compose
Application lifecycle

9.3 Application Architecture
Alur request:
Browser mengirim HTTP request.
Nginx menerima request dan meneruskannya ke aplikasi Go.
Chi melakukan routing dan middleware.
Authentication dan authorization memvalidasi akses.
Handler menjalankan business logic.
Modul mengakses PostgreSQL melalui pgx.
Templ menghasilkan HTML.
HTMX menangani respons fragment untuk interaksi dinamis.
Browser menampilkan hasil.
9.4 Suggested Project Structure
inpartner-lms/
├── cmd/
│   └── server/
│       └── main.go
│
├── internal/
│   ├── auth/
│   ├── user/
│   ├── role/
│   ├── registration/
│   ├── course/
│   ├── module/
│   ├── lesson/
│   ├── schedule/
│   ├── enrollment/
│   ├── assessment/
│   ├── progress/
│   ├── certificate/
│   ├── report/
│   └── audit/
│
├── db/
│   ├── migrations/
│   └── queries/
│
├── templates/
│   ├── layouts/
│   ├── components/
│   ├── auth/
│   ├── admin/
│   ├── instructor/
│   └── learner/
│
├── static/
│   ├── css/
│   ├── js/
│   └── images/
│
├── config/
├── Dockerfile
├── compose.yaml
├── go.mod
└── go.sum
Struktur ini merupakan baseline. Tidak perlu membuat lapisan repository, service, interface, dan domain untuk setiap operasi secara otomatis. Abstraksi ditambahkan ketika ada kebutuhan nyata.
9.5 Authentication & Security Architecture
Session-based authentication.
Password hashing menggunakan Argon2id atau bcrypt.
Cookie menggunakan HttpOnly, Secure, dan SameSite yang sesuai.
Proteksi CSRF pada operasi yang mengubah data.
RBAC dan resource-level authorization.
Login rate limiting.
Validasi input pada server.
Prepared statements atau parameterized queries.
Audit logging untuk aktivitas administratif.
Secret disimpan melalui environment atau secret management, bukan repository.
HTTPS wajib pada lingkungan production.

10. Infrastructure & Deployment
10.1 Deployment Architecture
MVP menggunakan satu VPS untuk menjalankan:
Ubuntu Server.
Nginx.
Go application.
PostgreSQL.
Static assets.
Backup process.
Redis dan message broker belum diperlukan pada tahap awal.
10.2 Initial Server Sizing
Resource
Recommended
CPU
2 vCPU
RAM
4 GB
Storage
30–40 GB SSD/NVMe
Operating System
Ubuntu LTS
Deployment
Single VPS
Database
PostgreSQL
Reverse Proxy
Nginx

Spesifikasi ini merupakan titik awal untuk pengujian, bukan jaminan kapasitas. Penggunaan CPU, RAM, disk, dan koneksi database harus dipantau setelah sistem digunakan.
10.3 Infrastructure Budget
Target biaya infrastruktur maksimal Rp150.000 per bulan.
Anggaran harus mencakup evaluasi terhadap:
VPS.
Domain dan DNS jika biaya bulanannya dihitung.
Backup eksternal.
Penyimpanan dokumen.
Biaya layanan email atau notifikasi jika menggunakan layanan berbayar.
Harga aktual bergantung pada penyedia dan periode pembayaran. Ketersediaan anggaran harus divalidasi sebelum memilih provider.
10.4 File & Media Storage
Untuk MVP:
File materi dapat disimpan di local storage VPS.
File harus disimpan di luar public web root.
Akses file harus melalui authorization.
Video pembelajaran sebaiknya menggunakan layanan video eksternal.
Backup file dilakukan secara terjadwal.
Struktur penyimpanan harus memungkinkan migrasi ke S3-compatible object storage.
Jangan menjadikan VPS sebagai hosting utama video pembelajaran karena kebutuhan bandwidth dan storage dapat meningkat dengan cepat.
10.5 Backup Strategy
Database backup harian.
Backup file materi secara berkala.
Backup disimpan di lokasi terpisah dari VPS.
Backup dienkripsi.
Retensi backup ditentukan sesuai kapasitas dan kebutuhan bisnis.
Restore backup harus diuji secara berkala.

11. Non-Functional Requirements
11.1 Performance
Halaman utama dan dashboard harus memiliki waktu respons yang wajar pada jaringan normal.
Query database harus menggunakan index yang sesuai.
Pagination digunakan untuk daftar pengguna, kursus, dan enrollment.
Proses pembuatan PDF tidak boleh menghambat request utama secara berlebihan.
Sistem harus diuji dengan skenario penggunaan serentak sesuai target pengguna awal.
11.2 Security
Seluruh komunikasi production menggunakan HTTPS.
Password tidak boleh disimpan dalam bentuk plaintext.
Hak akses harus divalidasi pada backend.
Data sensitif tidak boleh terekspos melalui response yang tidak berwenang.
File upload harus divalidasi berdasarkan tipe, ukuran, dan konten.
File upload tidak boleh dieksekusi sebagai script.
Aktivitas administratif penting harus tercatat.
Sistem harus menyediakan mekanisme pencadangan dan pemulihan data.
11.3 Reliability
Sistem harus menangani kegagalan database secara terkendali.
Operasi kritis harus menggunakan transaction.
Penerbitan sertifikat harus idempotent.
Proses yang gagal harus dapat dicoba kembali tanpa merusak konsistensi data.
Sistem harus memiliki prosedur pemulihan backup.
11.4 Maintainability
Kode dibagi berdasarkan modul bisnis.
Database schema dikelola melalui migration.
Konfigurasi dipisahkan dari source code.
Logging memiliki format yang konsisten.
Perubahan skema harus dapat ditinjau melalui version control.
Dokumentasi deployment dan konfigurasi harus tersedia.
11.5 Scalability
Arsitektur harus memungkinkan pengembangan berikutnya tanpa migrasi besar yang tidak diperlukan.
Kemungkinan pengembangan:
Object storage.
Background job processing.
Redis untuk caching atau kebutuhan tertentu.
Email dan WhatsApp notification.
Integrasi Google Workspace.
Course cohort dan enrollment berulang.
Analytics lanjutan.
Pemisahan layanan jika kebutuhan operasional benar-benar menuntutnya.

12. UI/UX Requirements
12.1 General Requirements
Responsive untuk desktop, tablet, dan mobile.
Navigasi sesuai role.
Tampilan konsisten pada seluruh modul.
Form memiliki validasi dan pesan kesalahan yang jelas.
Tabel mendukung pencarian, filter, dan pagination.
Status ditampilkan secara konsisten.
Konfirmasi tersedia untuk tindakan penting.
Aksesibilitas dasar diterapkan, termasuk label form, navigasi keyboard, dan kontras warna.
12.2 Main Pages
Public Pages
Landing Page.
Course Catalog.
Course Detail.
Registration.
Login.
Certificate Verification.
Learner Pages
Learner Dashboard.
My Courses.
Course Learning Page.
Learning Materials.
Assessment.
Learning Progress.
My Certificates.
Profile.
Instructor Pages
Instructor Dashboard.
Assigned Courses.
Course Materials.
Assessment Management.
Participant Progress.
Assessment Results.
Admin Pages
Admin Dashboard.
User Management.
Registration Approval.
Role Management.
Course Management.
Module and Material Management.
Training Schedule.
Enrollment Management.
Assessment Management.
Certificate Management.
Reports.
Audit Logs.
System Settings.

13. Acceptance Criteria
MVP dinyatakan memenuhi kebutuhan utama ketika kriteria berikut terpenuhi.
ID
Acceptance Criteria
AC-01
Pengguna eksternal dapat mengirim permohonan registrasi.
AC-02
Pengguna eksternal tidak dapat login sebelum approval.
AC-03
Administrator dapat menyetujui atau menolak permohonan.
AC-04
Pengguna internal dapat dibuat oleh administrator.
AC-05
Sistem menerapkan RBAC pada seluruh endpoint dan halaman terproteksi.
AC-06
Administrator dapat membuat dan mempublikasikan kursus.
AC-07
Instruktur dapat mengelola kursus yang ditugaskan.
AC-08
Administrator dapat membuat modul dan materi pembelajaran.
AC-09
Peserta dapat melakukan enrollment sesuai aturan kursus.
AC-10
Peserta dapat mengakses materi sesuai enrollment.
AC-11
Sistem dapat mencatat progres materi.
AC-12
Peserta dapat mengerjakan asesmen.
AC-13
Sistem dapat menghitung nilai asesmen objektif.
AC-14
Sistem dapat memvalidasi completion policy.
AC-15
Sertifikat diterbitkan otomatis setelah persyaratan terpenuhi.
AC-16
Sistem tidak menghasilkan sertifikat ganda untuk enrollment yang sama.
AC-17
Sertifikat dapat diunduh dan diverifikasi secara publik.
AC-18
Administrator dapat melihat laporan dasar.
AC-19
Backup database dapat dibuat dan proses restore berhasil diuji.
AC-20
Aplikasi production menggunakan HTTPS.


14. Development Roadmap
Phase 1: Foundation
Inisialisasi project Go.
Setup Chi, Templ, HTMX, dan Tailwind CSS.
Setup PostgreSQL.
Setup database migration.
Setup konfigurasi environment.
Implementasi logging.
Setup authentication dan session.
Implementasi RBAC.
Deliverable: Fondasi aplikasi dan autentikasi.
Phase 2: User & Administration
User Management.
External Registration.
Registration Approval.
Role Management.
Admin Dashboard.
Deliverable: Sistem manajemen pengguna dan approval.
Phase 3: Learning Management
Course Management.
Module Management.
Learning Material.
Training Schedule.
Instructor Assignment.
Deliverable: Sistem pengelolaan kursus dan materi.
Phase 4: Learning & Assessment
Enrollment.
Learning Interface.
Progress Tracking.
Assessment Management.
Quiz Attempt.
Automatic Scoring.
Deliverable: Proses pembelajaran terintegrasi.
Phase 5: Certificate & Reporting
Completion Policy.
Automatic Certificate.
Certificate PDF.
Certificate Verification.
Basic Reporting.
CSV Export.
Deliverable: Sistem penyelesaian kursus dan sertifikat.
Phase 6: Testing & Deployment
Functional Testing.
Authorization Testing.
Security Testing.
Database Consistency Testing.
Performance Testing.
Backup and Restore Testing.
Production Deployment.
User Acceptance Testing.
Deliverable: INPARTNER LMS MVP siap digunakan.

15. Risks & Mitigation
Risk
Impact
Mitigation
Approval tidak konsisten
Pengguna tidak dapat mengakses sistem dengan benar
Gunakan status workflow dan audit log
Hak akses salah konfigurasi
Kebocoran data
Backend authorization dan RBAC testing
Enrollment ganda
Data progres tidak konsisten
Unique constraints dan transaksi
Manipulasi nilai ujian
Sertifikat tidak valid
Validasi server-side dan penyimpanan jawaban yang aman
Sertifikat ganda
Ketidaksesuaian data
Idempotency dan unique constraint
Kehilangan data
Gangguan operasional
Backup eksternal dan restore testing
Storage VPS penuh
Materi tidak dapat diakses
Batas upload dan pemantauan kapasitas
Beban pengembangan meningkat
MVP terlambat
Batasi scope dan prioritaskan fitur inti
Ketergantungan video eksternal
Materi tidak dapat diakses
Gunakan tautan dan kebijakan penyediaan media yang jelas


16. Success Metrics
Keberhasilan MVP diukur melalui indikator berikut:
Metric
Measurement
Registration Processing
Persentase permohonan yang diproses
Approval Processing Time
Waktu dari registrasi hingga keputusan
Course Enrollment
Jumlah enrollment
Course Completion Rate
Persentase enrollment yang selesai
Assessment Pass Rate
Persentase peserta yang lulus asesmen
Certificate Issuance
Jumlah sertifikat yang berhasil diterbitkan
System Availability
Ketersediaan aplikasi
Data Recovery
Keberhasilan pengujian restore backup

Target angka untuk setiap metrik perlu ditetapkan bersama stakeholder setelah baseline penggunaan diketahui. Jangan menetapkan target persentase tanpa data operasional.

17. Assumptions & Open Decisions
PRD ini menggunakan asumsi:
INPARTNER LMS dikelola oleh satu organisasi.
Pengguna awal kurang dari 50 orang.
Pengguna eksternal wajib mendapatkan persetujuan administrator.
Pengguna internal dapat dibuat atau diimpor oleh administrator.
Sertifikat diterbitkan otomatis berdasarkan completion policy.
LMS pada tahap awal merupakan aplikasi web responsive.
Video pembelajaran menggunakan layanan eksternal.
Infrastruktur menggunakan satu VPS dengan anggaran maksimal Rp150.000 per bulan.
Kursus MVP tidak mendukung enrollment berulang dalam beberapa angkatan.
Keputusan yang masih perlu dikonfirmasi sebelum atau selama implementasi:
No.
Decision
Status
1
Apakah verifikasi email wajib sebelum approval?
Perlu konfirmasi
2
Apakah enrollment semua kursus terbuka bagi pengguna aktif?
Perlu konfirmasi
3
Apakah kursus eksternal memiliki kuota peserta?
Perlu konfirmasi
4
Apakah kehadiran menjadi syarat kelulusan?
Perlu konfirmasi
5
Apakah sertifikat menggunakan tanda tangan digital atau hanya identitas penerbit?
Perlu konfirmasi
6
Apakah diperlukan notifikasi email untuk approval dan sertifikat?
Perlu konfirmasi
7
Apakah pengguna eksternal harus mengisi informasi organisasi atau instansi?
Perlu konfirmasi
8
Apakah peserta boleh mengulang asesmen?
Perlu konfirmasi


18. Final Product Direction
INPARTNER LMS MVP akan dibangun sebagai aplikasi web berbasis modular monolith menggunakan Go, Chi, Templ, HTMX, Tailwind CSS, dan PostgreSQL.
Fokus utama pengembangan adalah menyediakan proses pembelajaran terintegrasi dari registrasi pengguna, persetujuan administrator, pengelolaan kursus, enrollment, pembelajaran, asesmen, hingga penerbitan sertifikat otomatis.
Prinsip pengembangan:
Simplicity: Menghindari kompleksitas arsitektur yang belum dibutuhkan.
Security: Menempatkan keamanan dan kontrol akses sebagai fondasi.
Data Integrity: Menjaga konsistensi data enrollment, assessment, progress, dan certificate.
Maintainability: Menggunakan struktur modular yang mudah dikembangkan.
Cost Efficiency: Mengoptimalkan infrastruktur sesuai anggaran dan skala penggunaan.
Incremental Development: Mengembangkan fitur berdasarkan prioritas dan validasi kebutuhan pengguna.
Keputusan arsitektur utama: Single-organization modular monolith, satu aplikasi Go, satu PostgreSQL database, dan satu VPS untuk deployment awal.
Target akhir: INPARTNER memiliki sistem pengelolaan pembelajaran yang terpusat, terukur, dan dapat dikembangkan secara bertahap sesuai kebutuhan operasional organisasi.


Catatan Implementasi v1.2 (Batch 1–5 + API internal + perbaikan analisis-2 Batch 1–4, Desember 2026)
- **API internal read-only** (`/api/v1`, ADR-011): katalog/detail/jadwal kursus (tanpa link meeting untuk non-enrolled), enrollment & progres sendiri, ringkasan laporan admin, verifikasi sertifikat, health publik; autentikasi session cookie web, tanpa endpoint tulis/API key publik. Dokumentasi OpenAPI di `/api/docs` + `/api/openapi.yaml` hanya admin dan nonaktif default di production (`API_DOCS_ENABLED=false`). Kontrak error selalu JSON (termasuk 401/403/404/405/429), kursus `internal_only` tidak dapat dibedakan dari tidak ada bagi yang tidak berhak.
- Phase 1–6 terimplementasi di kode; Phase 7 (hardening/backup/deploy) berupa skrip dan runbook — eksekusi restore drill di VPS target belum dilakukan dan merupakan gate go-live, bukan klaim production selesai.
- Asesmen: autosave draft jawaban + auto-submit saat waktu habis; soal/grading dibekukan selama ada attempt berjalan/terkirim; kunci jawaban disembunyikan selama retake masih tersedia.
- Zona waktu aplikasi eksplisit lewat `APP_TIMEZONE` (default `Asia/Jakarta`).
- Sertifikat yang dicabut (revoked) tidak diterbitkan ulang otomatis; penerbitan manual atas sertifikat revoked ditolak dengan pesan jelas. Keputusan produk soal jalur terbit ulang belum diambil. PDF yang gagal di-retry otomatis terbatas (maks 5 percobaan, backoff) oleh worker; retry manual admin tersedia.
- Migration wajib sebelum binary terkait melayani traffic: `00003` (daftar ulang staged), `00004` (draft jawaban), `00005` (retry PDF sertifikat), `00006` (indeks ekspor CSV), `00007` (CSRF token sesi diturunkan, tidak disimpan), `00008` (hash token verifikasi sertifikat, idle timeout sesi, rantai hash audit + trigger append-only UPDATE), `00009` (composite FK lintas-course asesmen/attempt/absensi), `00010` (composite FK progres/jawaban/draft + trigger append-only DELETE audit), `00011` (rantai hash audit v2 + constraint/trigger anti-truncate; verifikasi dengan `migrate verify-audit`). Jalankan semua migration sampai versi terakhir (`00011`) sebelum deploy binary terbaru; kebenaran down per versi ada di docs/deployment.md (`00008` ireversibel untuk link verifikasi lama).
- Audit log: metadata baru tidak menyimpan PII redundan; tampilan untuk learning_admin meredaksi PII dan memask IP. Append-only ditegakkan trigger database untuk UPDATE (kecuali nullifikasi aktor via FK saat user dihapus) dan DELETE, dilengkapi rantai hash; pemisahan role DB tetap pekerjaan deployment tersendiri untuk pertahanan berlapis.
- Completion tidak pernah vakum: kursus wajib mengaktifkan minimal satu syarat kelulusan, dan review asesmen tidak menampilkan benar/salah per soal selama retake masih tersedia. Aksi sensitif (pengaturan sistem, reset password admin, pencabutan sertifikat) mewajibkan re-auth kata sandi aktor di level service, dan mutasi pengelolaan kursus memeriksa ulang hak kelola di dalam transaksi untuk semua aktor.
