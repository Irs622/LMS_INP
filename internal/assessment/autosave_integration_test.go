package assessment

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"
)

// Regression tests: autosaved draft answers are restored on reload, are
// owner/audience/deadline gated, reject foreign questions/options, and are
// cleared on submit. Only runs against a TEST_DATABASE_URL ending in _test.
func TestAutosaveDraftAnswers(t *testing.T) {
	dbURL := testdb.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	mkUser := func(prefix, category string) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
			VALUES ($1, 'test-hash', 'Pengguna Uji', $2, 'active', 'PT Uji') RETURNING id
		`, prefix+"_"+suffix+"@example.test", category).Scan(&id); err != nil {
			t.Fatalf("insert user %s: %v", prefix, err)
		}
		return id
	}
	actorID := mkUser("autosave_actor", "internal")
	// Service mutations enforce CanManageCourse/admin for every actor
	// (Batch 4): the fixture actor needs a real admin role.
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_roles (user_id, role_id)
		SELECT $1, id FROM roles WHERE code = 'learning_admin'
		ON CONFLICT DO NOTHING
	`, actorID); err != nil {
		t.Fatalf("grant actor learning_admin: %v", err)
	}

	learnerID := mkUser("autosave_learner", "external")
	otherID := mkUser("autosave_other", "external")
	var courseID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO courses (code, slug, title, status, audience, created_by)
		VALUES ($1, $2, 'Kursus Autosave Uji', 'published', 'all', $3) RETURNING id
	`, "AUT"+suffix, "aut-"+suffix, actorID).Scan(&courseID); err != nil {
		t.Fatalf("insert course: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO enrollments (user_id, course_id, status, enrolled_by) VALUES ($1, $2, 'active', $3)
	`, learnerID, courseID, actorID); err != nil {
		t.Fatalf("insert enrollment: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM assessment_answer_drafts WHERE attempt_id IN (SELECT id FROM assessment_attempts WHERE assessment_id IN (SELECT id FROM assessments WHERE course_id = $1))`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM assessment_answers WHERE attempt_id IN (SELECT id FROM assessment_attempts WHERE assessment_id IN (SELECT id FROM assessments WHERE course_id = $1))`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM assessment_attempts WHERE assessment_id IN (SELECT id FROM assessments WHERE course_id = $1)`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM question_options WHERE question_id IN (SELECT id FROM questions WHERE assessment_id IN (SELECT id FROM assessments WHERE course_id = $1))`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM questions WHERE assessment_id IN (SELECT id FROM assessments WHERE course_id = $1)`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM assessments WHERE course_id = $1`, courseID)
		// audit_logs is append-only (migration 00010): rows stay; actor nullifies via FK on user delete.
		_, _ = pool.Exec(ctx, `DELETE FROM enrollments WHERE course_id = $1`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM courses WHERE id = $1`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id IN ($1, $2, $3)`, actorID, learnerID, otherID)
	})

	svc := NewService(pool, nil)
	in := SaveAssessmentInput{Title: "Asesmen Autosave", IsRequired: true, TimeLimitMinutes: 30, MaxAttempts: 2, PassingScore: 70}
	assessmentID, err := svc.Create(ctx, actorID, courseID, in, "127.0.0.1")
	if err != nil {
		t.Fatalf("create assessment: %v", err)
	}
	questionID, err := svc.AddQuestion(ctx, actorID, assessmentID, SaveQuestionInput{
		QuestionType: "single_choice", Prompt: "Ibu kota Indonesia?", Points: 10, SortOrder: 1,
		Options: []OptionInput{{Text: "Jakarta", IsCorrect: true}, {Text: "Bandung", IsCorrect: false}},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("add question: %v", err)
	}
	in.IsPublished = true
	if err := svc.Update(ctx, actorID, assessmentID, in, "127.0.0.1"); err != nil {
		t.Fatalf("publish assessment: %v", err)
	}
	attemptID, err := svc.StartAttempt(ctx, learnerID, courseID, assessmentID, "127.0.0.1")
	if err != nil {
		t.Fatalf("start attempt: %v", err)
	}
	view, err := svc.GetAttemptForTaking(ctx, learnerID, attemptID)
	if err != nil {
		t.Fatalf("get attempt: %v", err)
	}
	var correctID, wrongID int64
	for _, opt := range view.Questions[0].Options {
		if opt.OptionText == "Jakarta" {
			correctID = opt.ID
		} else {
			wrongID = opt.ID
		}
	}

	// Save, then reload: the draft choice is restored.
	if err := svc.SaveDraftAnswers(ctx, learnerID, attemptID, map[int64]int64{questionID: wrongID}); err != nil {
		t.Fatalf("save draft: %v", err)
	}
	view, err = svc.GetAttemptForTaking(ctx, learnerID, attemptID)
	if err != nil {
		t.Fatalf("reload attempt: %v", err)
	}
	if view.Questions[0].SelectedOptionID != wrongID {
		t.Fatalf("draft not restored: got %d want %d", view.Questions[0].SelectedOptionID, wrongID)
	}

	// Another user cannot autosave into this attempt.
	if err := svc.SaveDraftAnswers(ctx, otherID, attemptID, map[int64]int64{questionID: correctID}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("foreign autosave: got %v, want ErrForbidden", err)
	}
	// A question/option pair outside this assessment is rejected.
	if err := svc.SaveDraftAnswers(ctx, learnerID, attemptID, map[int64]int64{questionID + 999999: correctID}); !errors.Is(err, ErrInvalidAnswer) {
		t.Fatalf("foreign question autosave: got %v, want ErrInvalidAnswer", err)
	}
	if err := svc.SaveDraftAnswers(ctx, learnerID, attemptID, map[int64]int64{questionID: correctID + 999999}); !errors.Is(err, ErrInvalidAnswer) {
		t.Fatalf("foreign option autosave: got %v, want ErrInvalidAnswer", err)
	}

	// Audience gate: flipping the course to internal_only locks the external
	// learner out of autosave, same as taking/submitting.
	if _, err := pool.Exec(ctx, `UPDATE courses SET audience = 'internal_only' WHERE id = $1`, courseID); err != nil {
		t.Fatalf("flip audience: %v", err)
	}
	if err := svc.SaveDraftAnswers(ctx, learnerID, attemptID, map[int64]int64{questionID: correctID}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("audience-blocked autosave: got %v, want ErrForbidden", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE courses SET audience = 'all' WHERE id = $1`, courseID); err != nil {
		t.Fatalf("restore audience: %v", err)
	}

	// Submit grades the posted answers and clears drafts.
	if _, err := svc.SubmitAttempt(ctx, learnerID, attemptID, map[int64]int64{questionID: correctID}, "127.0.0.1"); err != nil {
		t.Fatalf("submit attempt: %v", err)
	}
	var drafts int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM assessment_answer_drafts WHERE attempt_id = $1`, attemptID).Scan(&drafts); err != nil {
		t.Fatalf("count drafts: %v", err)
	}
	if drafts != 0 {
		t.Fatalf("drafts must be cleared on submit, found %d", drafts)
	}
	// Autosave after submit is closed.
	if err := svc.SaveDraftAnswers(ctx, learnerID, attemptID, map[int64]int64{questionID: wrongID}); !errors.Is(err, ErrAttemptClosed) {
		t.Fatalf("autosave after submit: got %v, want ErrAttemptClosed", err)
	}

	// Expired attempt: autosave is rejected as expired (server deadline).
	attempt2ID, err := svc.StartAttempt(ctx, learnerID, courseID, assessmentID, "127.0.0.1")
	if err != nil {
		t.Fatalf("start second attempt: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE assessment_attempts SET started_at = NOW() - INTERVAL '2 hours', expires_at = NOW() - INTERVAL '1 minute' WHERE id = $1`, attempt2ID); err != nil {
		t.Fatalf("expire attempt: %v", err)
	}
	if err := svc.SaveDraftAnswers(ctx, learnerID, attempt2ID, map[int64]int64{questionID: correctID}); !errors.Is(err, ErrAttemptExpired) {
		t.Fatalf("autosave after expiry: got %v, want ErrAttemptExpired", err)
	}
}
