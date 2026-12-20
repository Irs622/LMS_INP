package assessment

import (
	"context"
	"strings"
	"testing"
)

// While a retake remains the per-question verdict is withheld
// server-side; the review must not render a lying "Salah (0)" badge on
// every question.
func TestAttemptResultBadgeWhileAnswerKeyHidden(t *testing.T) {
	render := func(hidden bool) string {
		var buf strings.Builder
		err := AttemptResultPage(AttemptResultView{
			Title: "Kuis", CourseTitle: "Kursus", AttemptNumber: 1,
			AnswerKeyHidden: hidden,
			Reviews: []AnswerReview{
				{Prompt: "Soal 1", SelectedText: "Pilihan A", CorrectOptionText: "Pilihan A", IsCorrect: !hidden, PointsAwarded: map[bool]float64{true: 0, false: 10}[hidden]},
				{Prompt: "Soal 2", SelectedText: "", CorrectOptionText: "Pilihan B"},
			},
		}).Render(context.Background(), &buf)
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		return buf.String()
	}

	hidden := render(true)
	if strings.Contains(hidden, "Salah (0)") || strings.Contains(hidden, "Benar (+") {
		t.Error("hidden answer key must not show Benar/Salah badges")
	}
	if !strings.Contains(hidden, "Pembahasan menyusul") {
		t.Error("hidden answer key should show the neutral badge")
	}

	shown := render(false)
	if !strings.Contains(shown, "Benar (+10.0)") {
		t.Error("revealed review should show the Benar badge with points")
	}
	if !strings.Contains(shown, "Tidak dijawab (0)") {
		t.Error("unanswered question should not be labelled Salah")
	}
}
