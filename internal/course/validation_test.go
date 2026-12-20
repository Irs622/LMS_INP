package course

import (
	"errors"
	"strings"
	"testing"
)

func validCourseInput() SaveInput {
	return SaveInput{
		Code: "MEAL-101", Slug: "meal-101", Title: "MEAL Dasar",
		Status: "draft", Audience: "all", EnrollmentMode: "self_enroll", RequireMandatoryLessons: true,
	}
}

func TestNormalizeRejectsNonFiniteMinScore(t *testing.T) {
	for _, raw := range []string{"NaN", "+Inf", "-Inf", "1e999"} {
		in := validCourseInput()
		in.RequireAssessments = true
		in.MinAssessmentScoreStr = raw
		if _, _, err := normalizeAndValidate(in); !errors.Is(err, ErrValidation) {
			t.Errorf("min score %q: err = %v, want ErrValidation", raw, err)
		}
	}
	in := validCourseInput()
	in.RequireAssessments = true
	in.MinAssessmentScoreStr = "70"
	if _, score, err := normalizeAndValidate(in); err != nil || score == nil || *score != 70 {
		t.Errorf("valid min score: score=%v err=%v", score, err)
	}
}

func TestNormalizeRejectsOverlongTitle(t *testing.T) {
	in := validCourseInput()
	in.Title = strings.Repeat("a", 201)
	if _, _, err := normalizeAndValidate(in); !errors.Is(err, ErrValidation) {
		t.Errorf("err = %v, want ErrValidation", err)
	}
}
