package enrollment

import "fmt"

// Outstanding lists, in plain Indonesian, every requirement still between
// the learner and passing. It reads the policy verdicts already stored on
// the snapshot, so it can never disagree with the completion rule.
func (s CourseProgressSnapshot) Outstanding() []string {
	if s.IsCompleted {
		return nil
	}
	var out []string
	if s.RequireMandatoryLessons && !s.LessonsMet {
		if left := s.TotalMandatoryLessons - s.CompletedMandatoryLessons; left > 0 {
			out = append(out, fmt.Sprintf("Selesaikan %d materi wajib lagi", left))
		} else {
			out = append(out, "Materi wajib belum tersedia di kursus ini")
		}
	}
	if s.RequireAssessments && !s.AssessmentsMet {
		left := s.TotalRequiredAssessments - s.PassedRequiredAssessments
		switch {
		case left > 0:
			out = append(out, fmt.Sprintf("Lulus %d asesmen wajib lagi", left))
		case s.TotalRequiredAssessments == 0:
			out = append(out, "Asesmen wajib belum tersedia di kursus ini")
		case s.MinAssessmentScore != nil:
			out = append(out, fmt.Sprintf("Naikkan rata-rata nilai asesmen ke minimal %.0f%%", *s.MinAssessmentScore))
		default:
			out = append(out, "Naikkan nilai asesmen wajib")
		}
	}
	if s.RequireAttendance && !s.AttendanceMet {
		out = append(out, "Hadir di sesi pelatihan dan tercatat oleh instruktur")
	}
	return out
}

// LessonsDoneNotPassed reports a learner whose lessons read 100% while
// another requirement is still open.
func (s CourseProgressSnapshot) LessonsDoneNotPassed() bool {
	return !s.IsCompleted && s.TotalMandatoryLessons > 0 &&
		s.CompletedMandatoryLessons >= s.TotalMandatoryLessons && len(s.Outstanding()) > 0
}
