package assessment

import (
	"errors"
	"testing"
)

func TestValidateQuestionInput(t *testing.T) {
	t.Run("valid single_choice", func(t *testing.T) {
		got, err := ValidateQuestionInput(SaveQuestionInput{
			QuestionType: "single_choice",
			Prompt:       "  Apa kepanjangan MEAL? ",
			Points:       2,
			Options: []OptionInput{
				{Text: "Monitoring, Evaluation, Accountability, Learning", IsCorrect: true},
				{Text: "Management, Execution, Audit, Leadership", IsCorrect: false},
				{Text: "", IsCorrect: false},
			},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got.Options) != 2 || got.SortOrder != 1 {
			t.Fatalf("unexpected normalized output: %+v", got)
		}
	})

	t.Run("rejects multiple correct options", func(t *testing.T) {
		_, err := ValidateQuestionInput(SaveQuestionInput{
			QuestionType: "single_choice",
			Prompt:       "Soal ganda benar",
			Points:       1,
			Options: []OptionInput{
				{Text: "A", IsCorrect: true},
				{Text: "B", IsCorrect: true},
			},
		})
		if !errors.Is(err, ErrValidation) {
			t.Fatalf("expected ErrValidation, got %v", err)
		}
	})

	t.Run("rejects single_choice with fewer than 2 options", func(t *testing.T) {
		_, err := ValidateQuestionInput(SaveQuestionInput{
			QuestionType: "single_choice",
			Prompt:       "Kurang opsi",
			Points:       1,
			Options:      []OptionInput{{Text: "A", IsCorrect: true}},
		})
		if !errors.Is(err, ErrValidation) {
			t.Fatalf("expected ErrValidation, got %v", err)
		}
	})

	t.Run("valid true_false", func(t *testing.T) {
		got, err := ValidateQuestionInput(SaveQuestionInput{
			QuestionType: "true_false",
			Prompt:       "Go mendukung kompilasi static binary.",
			Points:       1,
			Options: []OptionInput{
				{Text: "Benar", IsCorrect: true},
				{Text: "Salah", IsCorrect: false},
			},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got.Options) != 2 {
			t.Fatalf("expected 2 options, got %d", len(got.Options))
		}
	})

	t.Run("rejects unsupported question type", func(t *testing.T) {
		_, err := ValidateQuestionInput(SaveQuestionInput{
			QuestionType: "essay",
			Prompt:       "Jelaskan...",
			Points:       5,
		})
		if !errors.Is(err, ErrValidation) {
			t.Fatalf("expected ErrValidation, got %v", err)
		}
	})
}

func TestGradeAnswers(t *testing.T) {
	questions := []Question{
		{
			ID:     1,
			Points: 2,
			Options: []QuestionOption{
				{ID: 11, IsCorrect: true},
				{ID: 12, IsCorrect: false},
			},
		},
		{
			ID:     2,
			Points: 3,
			Options: []QuestionOption{
				{ID: 21, IsCorrect: false},
				{ID: 22, IsCorrect: true},
			},
		},
	}

	t.Run("all correct passes", func(t *testing.T) {
		res, err := GradeAnswers(questions, map[int64]int64{1: 11, 2: 22}, 70)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Score != 5 || res.MaxScore != 5 || res.Percentage != 100 || !res.Passed {
			t.Fatalf("unexpected grade outcome: %+v", res)
		}
	})

	t.Run("partial score fails below threshold", func(t *testing.T) {
		res, err := GradeAnswers(questions, map[int64]int64{1: 11, 2: 21}, 70)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		// 2 / 5 = 40%
		if res.Score != 2 || res.MaxScore != 5 || res.Percentage != 40 || res.Passed {
			t.Fatalf("unexpected partial grade outcome: %+v", res)
		}
	})

	t.Run("rejects option belonging to another question", func(t *testing.T) {
		_, err := GradeAnswers(questions, map[int64]int64{1: 22}, 70)
		if !errors.Is(err, ErrInvalidAnswer) {
			t.Fatalf("expected ErrInvalidAnswer, got %v", err)
		}
	})
}
