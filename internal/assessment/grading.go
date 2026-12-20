package assessment

import (
	"fmt"
	"inpartner-lms/internal/validate"
	"math"
	"strings"
)

// ValidateQuestionInput normalizes and validates single_choice or true_false question inputs.
func ValidateQuestionInput(in SaveQuestionInput) (SaveQuestionInput, error) {
	out := SaveQuestionInput{
		QuestionType: strings.TrimSpace(in.QuestionType),
		Prompt:       strings.TrimSpace(in.Prompt),
		Points:       in.Points,
		SortOrder:    in.SortOrder,
	}
	if out.Prompt == "" {
		return out, fmt.Errorf("%w: teks pertanyaan wajib diisi", ErrValidation)
	}
	if err := validate.MaxLen("teks pertanyaan", out.Prompt, 2000); err != nil {
		return out, fmt.Errorf("%w: %s", ErrValidation, err.Error())
	}
	if math.IsNaN(out.Points) || math.IsInf(out.Points, 0) || out.Points <= 0 || out.Points > 1000 {
		return out, fmt.Errorf("%w: poin soal harus lebih dari 0 dan maksimal 1000", ErrValidation)
	}
	if out.SortOrder <= 0 {
		out.SortOrder = 1
	}
	if out.SortOrder > 10000 {
		return out, fmt.Errorf("%w: urutan soal maksimal 10000", ErrValidation)
	}

	switch out.QuestionType {
	case "single_choice":
		var cleanOpts []OptionInput
		correctCount := 0
		for _, opt := range in.Options {
			txt := strings.TrimSpace(opt.Text)
			if txt == "" {
				continue
			}
			if err := validate.MaxLen("pilihan jawaban", txt, 500); err != nil {
				return out, fmt.Errorf("%w: %s", ErrValidation, err.Error())
			}
			cleanOpts = append(cleanOpts, OptionInput{Text: txt, IsCorrect: opt.IsCorrect})
			if opt.IsCorrect {
				correctCount++
			}
		}
		if len(cleanOpts) < 2 || len(cleanOpts) > 6 {
			return out, fmt.Errorf("%w: soal pilihan ganda harus memiliki 2 hingga 6 pilihan jawaban", ErrValidation)
		}
		if correctCount != 1 {
			return out, fmt.Errorf("%w: soal harus memiliki tepat satu pilihan jawaban yang benar", ErrValidation)
		}
		out.Options = cleanOpts

	case "true_false":
		if len(in.Options) != 2 {
			return out, fmt.Errorf("%w: soal benar/salah harus memiliki 2 pilihan (Benar dan Salah)", ErrValidation)
		}
		correctCount := 0
		cleanOpts := make([]OptionInput, 2)
		for i := 0; i < 2; i++ {
			txt := strings.TrimSpace(in.Options[i].Text)
			if txt == "" {
				if i == 0 {
					txt = "Benar"
				} else {
					txt = "Salah"
				}
			}
			cleanOpts[i] = OptionInput{Text: txt, IsCorrect: in.Options[i].IsCorrect}
			if in.Options[i].IsCorrect {
				correctCount++
			}
		}
		if correctCount != 1 {
			return out, fmt.Errorf("%w: soal benar/salah harus memiliki tepat satu jawaban yang benar", ErrValidation)
		}
		out.Options = cleanOpts

	default:
		return out, fmt.Errorf("%w: tipe soal hanya mendukung pilihan ganda tunggal atau benar/salah", ErrValidation)
	}

	return out, nil
}

// GradeAnswers grades selected option IDs strictly on the server against questions.
func GradeAnswers(questions []Question, selected map[int64]int64, passingScore float64) (GradeOutcome, error) {
	if len(questions) == 0 {
		return GradeOutcome{}, ErrAssessmentNotReady
	}

	questionMap := make(map[int64]Question, len(questions))
	for _, q := range questions {
		questionMap[q.ID] = q
	}

	for qID, optID := range selected {
		q, ok := questionMap[qID]
		if !ok {
			return GradeOutcome{}, ErrInvalidAnswer
		}
		validOpt := false
		for _, opt := range q.Options {
			if opt.ID == optID {
				validOpt = true
				break
			}
		}
		if !validOpt {
			return GradeOutcome{}, ErrInvalidAnswer
		}
	}

	var score, maxScore float64
	answers := make([]GradedAnswer, 0, len(selected))

	for _, q := range questions {
		maxScore += q.Points
		chosenID, answered := selected[q.ID]
		if !answered {
			continue
		}

		var correctID int64
		for _, opt := range q.Options {
			if opt.IsCorrect {
				correctID = opt.ID
				break
			}
		}

		isCorrect := correctID > 0 && chosenID == correctID
		awarded := 0.0
		if isCorrect {
			awarded = q.Points
			score += q.Points
		}
		answers = append(answers, GradedAnswer{
			QuestionID:       q.ID,
			SelectedOptionID: chosenID,
			IsCorrect:        isCorrect,
			PointsAwarded:    awarded,
		})
	}

	if maxScore <= 0 {
		return GradeOutcome{}, ErrAssessmentNotReady
	}

	percentage := math.Round((score/maxScore)*10000) / 100
	if percentage > 100 {
		percentage = 100
	}

	return GradeOutcome{
		Score:      math.Round(score*100) / 100,
		MaxScore:   math.Round(maxScore*100) / 100,
		Percentage: percentage,
		Passed:     percentage+1e-9 >= passingScore,
		Answers:    answers,
	}, nil
}
