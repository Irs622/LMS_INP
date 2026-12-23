package role

// roleDescription explains each fixed role in Indonesian. The seeded text in
// the roles table mixes in English terms, so it is only the fallback.
func roleDescription(code, fallback string) string {
	switch code {
	case "super_admin":
		return "Mengatur seluruh sistem, termasuk peran, pengaturan, dan akun Super Admin lain."
	case "learning_admin":
		return "Mengelola pengguna selain Super Admin, persetujuan registrasi, kursus, jadwal, pendaftaran, sertifikat, dan laporan."
	case "instructor":
		return "Mengelola materi, asesmen, dan absensi, serta memantau peserta pada kursus yang ditugaskan."
	case "learner":
		return "Mengikuti kursus, mengerjakan asesmen, melihat progres, dan mengunduh sertifikat miliknya."
	}
	return fallback
}
