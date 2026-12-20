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

// Regression tests: an assessment with a live or submitted attempt is frozen
// for question and grading changes, and the answer key stays hidden while a
// retake is still available.
//
// They only run against an explicitly configured test database whose name
// ends in "_test" (TEST_DATABASE_URL); otherwise they skip.
func TestAssessmentFreezeAndAnswerKeyHiding(t *testing.T) {
	dbURL := testdb.URL(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool, err := database.Connect(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect test database: %v", err)
	}
	defer pool.Close()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	mkUser := func(prefix string) int64 {
		t.Helper()
		var id int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO users (email, password_hash, full_name, category, status, organization_name)
			VALUES ($1, 'test-hash', 'Pengguna Uji', 'internal', 'active', 'PT Uji') RETURNING id
		`, prefix+"_"+suffix+"@example.test").Scan(&id); err != nil {
			t.Fatalf("insert user %s: %v", prefix, err)
		}
		return id
	}
	actorID := mkUser("freeze_actor")
	// Service mutations enforce CanManageCourse/admin for every actor
	// (Batch 4): the fixture actor needs a real admin role.
	if _, err := pool.Exec(ctx, `
		INSERT INTO user_roles (user_id, role_id)
		SELECT $1, id FROM roles WHERE code = 'learning_admin'
		ON CONFLICT DO NOTHING
	`, actorID); err != nil {
		t.Fatalf("grant actor learning_admin: %v", err)
	}

	learnerID := mkUser("freeze_learner")
	var courseID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO courses (code, slug, title, status, audience, created_by)
		VALUES ($1, $2, 'Kursus Beku Uji', 'published', 'all', $3) RETURNING id
	`, "FRZ"+suffix, "frz-"+suffix, actorID).Scan(&courseID); err != nil {
		t.Fatalf("insert course: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO enrollments (user_id, course_id, status, enrolled_by) VALUES ($1, $2, 'active', $3)
	`, learnerID, courseID, actorID); err != nil {
		t.Fatalf("insert enrollment: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM assessment_answers WHERE attempt_id IN (SELECT id FROM assessment_attempts WHERE assessment_id IN (SELECT id FROM assessments WHERE course_id = $1))`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM assessment_attempts WHERE assessment_id IN (SELECT id FROM assessments WHERE course_id = $1)`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM question_options WHERE question_id IN (SELECT id FROM questions WHERE assessment_id IN (SELECT id FROM assessments WHERE course_id = $1))`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM questions WHERE assessment_id IN (SELECT id FROM assessments WHERE course_id = $1)`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM assessments WHERE course_id = $1`, courseID)
		// audit_logs is append-only (migration 00010): rows stay; actor nullifies via FK on user delete.
		_, _ = pool.Exec(ctx, `DELETE FROM enrollments WHERE course_id = $1`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM courses WHERE id = $1`, courseID)
		_, _ = pool.Exec(ctx, `DELETE FROM users WHERE id IN ($1, $2)`, actorID, learnerID)
	})

	svc := NewService(pool, nil)
	in := SaveAssessmentInput{
		Title: "Asesmen Beku", IsRequired: true, TimeLimitMinutes: 30,
		MaxAttempts: 2, PassingScore: 70,
	}
	assessmentID, err := svc.Create(ctx, actorID, courseID, in, "127.0.0.1")
	if err != nil {
		t.Fatalf("create assessment: %v", err)
	}
	question := SaveQuestionInput{
		QuestionType: "single_choice", Prompt: "Ibu kota Indonesia?", Points: 10, SortOrder: 1,
		Options: []OptionInput{{Text: "Jakarta", IsCorrect: true}, {Text: "Bandung", IsCorrect: false}},
	}
	questionID, err := svc.AddQuestion(ctx, actorID, assessmentID, question, "127.0.0.1")
	if err != nil {
		t.Fatalf("add question before attempts: %v", err)
	}
	in.IsPublished = true
	if err := svc.Update(ctx, actorID, assessmentID, in, "127.0.0.1"); err != nil {
		t.Fatalf("publish assessment: %v", err)
	}

	attemptID, err := svc.StartAttempt(ctx, learnerID, courseID, assessmentID, "127.0.0.1")
	if err != nil {
		t.Fatalf("start attempt: %v", err)
	}

	// Frozen while the attempt is in progress.
	if _, err := svc.AddQuestion(ctx, actorID, assessmentID, question, "127.0.0.1"); !errors.Is(err, ErrAssessmentFrozen) {
		t.Fatalf("add question during attempt: got %v, want ErrAssessmentFrozen", err)
	}
	if _, err := svc.DeleteQuestion(ctx, actorID, questionID, "127.0.0.1"); !errors.Is(err, ErrAssessmentFrozen) {
		t.Fatalf("delete question during attempt: got %v, want ErrAssessmentFrozen", err)
	}
	changed := in
	changed.PassingScore = 80
	if err := svc.Update(ctx, actorID, assessmentID, changed, "127.0.0.1"); !errors.Is(err, ErrAssessmentFrozen) {
		t.Fatalf("change passing score during attempt: got %v, want ErrAssessmentFrozen", err)
	}
	// Non-grading metadata may still change.
	renamed := in
	renamed.Title = "Asesmen Beku (renamed)"
	if err := svc.Update(ctx, actorID, assessmentID, renamed, "127.0.0.1"); err != nil {
		t.Fatalf("rename during attempt should be allowed: %v", err)
	}

	view, err := svc.GetAttemptForTaking(ctx, learnerID, attemptID)
	if err != nil {
		t.Fatalf("get attempt for taking: %v", err)
	}
	var correctID, wrongID int64
	for _, opt := range view.Questions[0].Options {
		if opt.OptionText == "Jakarta" {
			correctID = opt.ID
		} else {
			wrongID = opt.ID
		}
	}
	if _, err := svc.SubmitAttempt(ctx, learnerID, attemptID, map[int64]int64{questionID: wrongID}, "127.0.0.1"); err != nil {
		t.Fatalf("submit first attempt: %v", err)
	}

	// Still frozen after submission, and the key is hidden while a retake remains.
	if _, err := svc.AddQuestion(ctx, actorID, assessmentID, question, "127.0.0.1"); !errors.Is(err, ErrAssessmentFrozen) {
		t.Fatalf("add question after submission: got %v, want ErrAssessmentFrozen", err)
	}
	res, err := svc.GetAttemptResult(ctx, learnerID, attemptID)
	if err != nil {
		t.Fatalf("get first result: %v", err)
	}
	if !res.AnswerKeyHidden || len(res.Reviews) != 1 || res.Reviews[0].CorrectOptionText != "" {
		t.Fatalf("answer key must be hidden while retake remains: %+v", res)
	}

	attempt2ID, err := svc.StartAttempt(ctx, learnerID, courseID, assessmentID, "127.0.0.1")
	if err != nil {
		t.Fatalf("start second attempt: %v", err)
	}
	if _, err := svc.SubmitAttempt(ctx, learnerID, attempt2ID, map[int64]int64{questionID: correctID}, "127.0.0.1"); err != nil {
		t.Fatalf("submit second attempt: %v", err)
	}
	res2, err := svc.GetAttemptResult(ctx, learnerID, attempt2ID)
	if err != nil {
		t.Fatalf("get second result: %v", err)
	}
	if res2.AnswerKeyHidden || len(res2.Reviews) != 1 || res2.Reviews[0].CorrectOptionText != "Jakarta" {
		t.Fatalf("answer key must be shown once attempts are exhausted: %+v", res2)
	}
}
