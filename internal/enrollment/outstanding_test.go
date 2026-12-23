package enrollment

import (
	"slices"
	"testing"
)

func TestOutstandingRequirements(t *testing.T) {
	min := 75.0
	full := CourseProgressSnapshot{
		RequireMandatoryLessons: true, LessonsMet: true, CompletedMandatoryLessons: 4, TotalMandatoryLessons: 4,
	}
	needsRest := full
	needsRest.RequireAssessments, needsRest.TotalRequiredAssessments, needsRest.PassedRequiredAssessments = true, 2, 1
	needsRest.RequireAttendance = true
	lowScore := full
	lowScore.RequireAssessments, lowScore.TotalRequiredAssessments, lowScore.PassedRequiredAssessments, lowScore.MinAssessmentScore = true, 1, 1, &min
	done := needsRest
	done.IsCompleted = true

	for name, tc := range map[string]struct {
		snap     CourseProgressSnapshot
		want     []string
		stuckAt1 bool
	}{
		"all met":               {full, nil, false},
		"assessment+attendance": {needsRest, []string{"Lulus 1 asesmen wajib lagi", "Hadir di sesi pelatihan dan tercatat oleh instruktur"}, true},
		"average too low":       {lowScore, []string{"Naikkan rata-rata nilai asesmen ke minimal 75%"}, true},
		"already completed":     {done, nil, false},
		"lessons left": {CourseProgressSnapshot{RequireMandatoryLessons: true, CompletedMandatoryLessons: 1, TotalMandatoryLessons: 4},
			[]string{"Selesaikan 3 materi wajib lagi"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := tc.snap.Outstanding(); !slices.Equal(got, tc.want) {
				t.Errorf("Outstanding() = %q, want %q", got, tc.want)
			}
			if got := tc.snap.LessonsDoneNotPassed(); got != tc.stuckAt1 {
				t.Errorf("LessonsDoneNotPassed() = %v, want %v", got, tc.stuckAt1)
			}
		})
	}
}
