package web

// auditActionLabels turns stored audit action codes into sentences people
// can read. The code itself stays the filter key and the stored value.
var auditActionLabels = map[string]string{
	"assessment.attempt_auto_submitted":          "Percobaan asesmen dikumpulkan otomatis",
	"assessment.attempt_started":                 "Memulai percobaan asesmen",
	"assessment.attempt_submitted":               "Mengumpulkan percobaan asesmen",
	"assessment.created":                         "Membuat asesmen",
	"assessment.deleted":                         "Menghapus asesmen",
	"assessment.published":                       "Menerbitkan asesmen",
	"assessment.question_added":                  "Menambah soal asesmen",
	"assessment.question_deleted":                "Menghapus soal asesmen",
	"assessment.updated":                         "Mengubah asesmen",
	"audit.logs_viewed":                          "Membuka log audit",
	"auth.login":                                 "Masuk ke akun",
	"auth.login_blocked_inactive":                "Masuk ditolak, akun belum aktif",
	"auth.login_blocked_suspended":               "Masuk ditolak, akun ditangguhkan",
	"auth.login_failed":                          "Gagal masuk",
	"auth.logout":                                "Keluar dari akun",
	"auth.mfa_challenge_created":                 "Memulai verifikasi dua faktor (MFA)",
	"auth.mfa_disabled":                          "Menonaktifkan autentikasi dua faktor (MFA)",
	"auth.mfa_enabled":                           "Mengaktifkan autentikasi dua faktor (MFA)",
	"auth.mfa_failed":                            "Gagal verifikasi kode MFA",
	"auth.mfa_recovery_regenerated":              "Membuat ulang kode pemulihan MFA",
	"auth.password_changed":                      "Mengganti kata sandi",
	"certificate.downloaded":                     "Mengunduh sertifikat",
	"certificate.issued":                         "Menerbitkan sertifikat",
	"certificate.pdf_retried":                    "Membuat ulang PDF sertifikat",
	"certificate.revoked":                        "Mencabut sertifikat",
	"certificate.verification_token_regenerated": "Memperbarui tautan verifikasi",
	"course.created":                             "Membuat kursus",
	"course.instructor_assigned":                 "Menugaskan instruktur",
	"course.instructor_removed":                  "Melepas instruktur",
	"course.published":                           "Menerbitkan kursus",
	"course.status_changed":                      "Mengubah status kursus",
	"course.thumbnail_updated":                   "Mengganti gambar kursus",
	"course.updated":                             "Mengubah kursus",
	"enrollment.completed":                       "Menyelesaikan kursus",
	"enrollment.completion_policy_drift":         "Syarat lulus berubah setelah kursus selesai",
	"enrollment.created":                         "Mendaftarkan peserta ke kursus",
	"enrollment.status_changed":                  "Mengubah status pendaftaran",
	"lesson.created":                             "Membuat materi",
	"lesson.deleted":                             "Menghapus materi",
	"lesson.updated":                             "Mengubah materi",
	"lesson_material.deleted":                    "Menghapus berkas materi",
	"lesson_material.uploaded":                   "Mengunggah berkas materi",
	"lesson_progress.completed":                  "Menyelesaikan materi",
	"module.created":                             "Membuat modul",
	"module.deleted":                             "Menghapus modul",
	"module.updated":                             "Mengubah modul",
	"registration.approved":                      "Menyetujui registrasi",
	"registration.list_viewed":                   "Membuka daftar registrasi",
	"registration.rejected":                      "Menolak registrasi",
	"registration.submitted":                     "Mengajukan registrasi",
	"report.enrollments_export_started":          "Memulai ekspor laporan",
	"report.enrollments_exported":                "Mengekspor laporan",
	"role.assigned":                              "Mengubah peran pengguna",
	"schedule.attendance_marked":                 "Mencatat kehadiran",
	"schedule.created":                           "Membuat jadwal",
	"schedule.status_changed":                    "Mengubah status jadwal",
	"schedule.updated":                           "Mengubah jadwal",
	"settings.updated":                           "Mengubah pengaturan sistem",
	"system_settings.updated":                    "Mengubah pengaturan sistem",
	"user.internal_created":                      "Membuat akun pengguna",
	"user.password_reset_by_admin":               "Mengatur ulang kata sandi pengguna",
	"user.profile_updated":                       "Memperbarui profil",
	"user.status_changed":                        "Mengubah status pengguna",
	"user.updated":                               "Mengubah data pengguna",
}

// AuditActionLabel returns the readable label for an audit action, or the
// code itself when none is known, so no entry is ever hidden.
func AuditActionLabel(action string) string {
	if label, ok := auditActionLabels[action]; ok {
		return label
	}
	return action
}
