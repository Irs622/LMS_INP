package progress

import "testing"

func floatPtr(v float64) *float64 {
	return &v
}

func TestEvaluatePolicy(t *testing.T) {
	cases := []struct {
		name           string
		in             PolicyInput
		wantPercent    int
		wantLessons    bool
		wantAssess     bool
		wantAttendance bool
		wantEligible   bool
	}{
		{
			name: "all policies satisfied",
			in: PolicyInput{
				CompletedMandatoryLessons: 4,
				TotalMandatoryLessons:     4,
				PassedRequiredAssessments: 2,
				TotalRequiredAssessments:  2,
				AvgBestScore:              floatPtr(85.0),
				RequireMandatoryLessons:   true,
				RequireAssessments:        true,
				MinAssessmentScore:        floatPtr(75.0),
				RequireAttendance:         true,
				AttendancePresent:         true,
			},
			wantPercent:    100,
			wantLessons:    true,
			wantAssess:     true,
			wantAttendance: true,
			wantEligible:   true,
		},
		{
			name: "missing one mandatory lesson",
			in: PolicyInput{
				CompletedMandatoryLessons: 2,
				TotalMandatoryLessons:     4,
				PassedRequiredAssessments: 1,
				TotalRequiredAssessments:  1,
				AvgBestScore:              floatPtr(90.0),
				RequireMandatoryLessons:   true,
				RequireAssessments:        true,
				MinAssessmentScore:        floatPtr(75.0),
			},
			wantPercent:    50,
			wantLessons:    false,
			wantAssess:     true,
			wantAttendance: true,
			wantEligible:   false,
		},
		{
			name: "assessment passed individually but below course min_assessment_score",
			in: PolicyInput{
				CompletedMandatoryLessons: 3,
				TotalMandatoryLessons:     3,
				PassedRequiredAssessments: 1,
				TotalRequiredAssessments:  1,
				AvgBestScore:              floatPtr(72.5),
				RequireMandatoryLessons:   true,
				RequireAssessments:        true,
				MinAssessmentScore:        floatPtr(80.0),
			},
			wantPercent:    100,
			wantLessons:    true,
			wantAssess:     false,
			wantAttendance: true,
			wantEligible:   false,
		},
		{
			name: "require_assessments true with zero published required assessments blocks completion",
			in: PolicyInput{
				CompletedMandatoryLessons: 2,
				TotalMandatoryLessons:     2,
				PassedRequiredAssessments: 0,
				TotalRequiredAssessments:  0,
				RequireMandatoryLessons:   true,
				RequireAssessments:        true,
			},
			wantPercent:    100,
			wantLessons:    true,
			wantAssess:     false,
			wantAttendance: true,
			wantEligible:   false,
		},
		{
			name: "attendance required but not present",
			in: PolicyInput{
				CompletedMandatoryLessons: 1,
				TotalMandatoryLessons:     1,
				RequireMandatoryLessons:   true,
				RequireAssessments:        false,
				RequireAttendance:         true,
				AttendancePresent:         false,
			},
			wantPercent:    100,
			wantLessons:    true,
			wantAssess:     true,
			wantAttendance: false,
			wantEligible:   false,
		},
		{
			name: "require_mandatory_lessons true with zero mandatory lessons blocks completion",
			in: PolicyInput{
				CompletedMandatoryLessons: 0,
				TotalMandatoryLessons:     0,
				RequireMandatoryLessons:   true,
				RequireAssessments:        false,
				RequireAttendance:         false,
			},
			wantPercent:    0,
			wantLessons:    false,
			wantAssess:     true,
			wantAttendance: true,
			wantEligible:   false,
		},
		{
			name: "all requirements explicitly disabled with nothing configured is eligible",
			in: PolicyInput{
				RequireMandatoryLessons: false,
				RequireAssessments:      false,
				RequireAttendance:       false,
			},
			wantPercent:    0,
			wantLessons:    true,
			wantAssess:     true,
			wantAttendance: true,
			wantEligible:   true,
		},
		{
			name: "lessons not required and assessments not required",
			in: PolicyInput{
				CompletedMandatoryLessons: 0,
				TotalMandatoryLessons:     3,
				RequireMandatoryLessons:   false,
				RequireAssessments:        false,
				RequireAttendance:         false,
			},
			wantPercent:    0,
			wantLessons:    true,
			wantAssess:     true,
			wantAttendance: true,
			wantEligible:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluatePolicy(tc.in)
			if got.LessonPercent != tc.wantPercent {
				t.Fatalf("LessonPercent = %d, want %d", got.LessonPercent, tc.wantPercent)
			}
			if got.LessonsMet != tc.wantLessons {
				t.Fatalf("LessonsMet = %v, want %v", got.LessonsMet, tc.wantLessons)
			}
			if got.AssessmentsMet != tc.wantAssess {
				t.Fatalf("AssessmentsMet = %v, want %v", got.AssessmentsMet, tc.wantAssess)
			}
			if got.AttendanceMet != tc.wantAttendance {
				t.Fatalf("AttendanceMet = %v, want %v", got.AttendanceMet, tc.wantAttendance)
			}
			if got.Eligible != tc.wantEligible {
				t.Fatalf("Eligible = %v, want %v", got.Eligible, tc.wantEligible)
			}
		})
	}
}
