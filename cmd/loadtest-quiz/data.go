package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"maps"
	"math"
	"strconv"
	"strings"
	"time"

	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/database"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// quizData identifies the rows created for one run.
type quizData struct {
	run          string
	secret       string // login password shared by this run's participants
	courseID     int64
	courseSlug   string
	lessonID     int64
	assessmentID int64
	correct      map[int64]bool // options that are right
}

func (q quizData) email(index int) string {
	return fmt.Sprintf("%s-%d@loadtest.invalid", q.run, index+1)
}

// seed creates a published course with one quiz and an enrolled learner per
// participant. Every run uses new rows, so runs can be repeated.
func seed(ctx context.Context, pool *pgxpool.Pool, o options) (quizData, error) {
	quiz := quizData{
		run:     "lt" + strconv.FormatInt(time.Now().UnixMilli(), 36),
		secret:  rand.Text(),
		correct: map[int64]bool{},
	}
	hash, err := auth.HashPassword(ctx, quiz.secret)
	if err != nil {
		return quiz, err
	}
	// Time enough for the slowest schedule plus retries.
	minutes := 30 + int(math.Ceil((time.Duration(o.questions) * o.think * 3).Minutes()))
	err = database.WithTx(ctx, pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			INSERT INTO courses (code, slug, title, status, require_mandatory_lessons)
			VALUES ($1, $1, 'Uji beban kuis ' || $1, 'published', FALSE) RETURNING id
		`, quiz.run).Scan(&quiz.courseID); err != nil {
			return err
		}
		quiz.courseSlug = quiz.run
		var moduleID int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO course_modules (course_id, title, sort_order, is_published)
			VALUES ($1, 'Modul Uji Beban', 1, TRUE) RETURNING id
		`, quiz.courseID).Scan(&moduleID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO lessons (module_id, course_id, title, content_type, body_markdown, sort_order, is_mandatory, is_published)
			VALUES ($1, $2, 'Materi Pengantar Uji Beban', 'article', 'Ringkasan materi untuk simulasi beban baca.', 1, FALSE, TRUE)
			RETURNING id
		`, moduleID, quiz.courseID).Scan(&quiz.lessonID); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO assessments (course_id, title, time_limit_minutes, max_attempts, is_published)
			VALUES ($1, 'Kuis uji beban', $2, 1, TRUE) RETURNING id
		`, quiz.courseID, minutes).Scan(&quiz.assessmentID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO questions (assessment_id, question_type, prompt, sort_order)
			SELECT $1, 'single_choice', 'Pertanyaan uji beban nomor ' || n, n FROM generate_series(1, $2::int) n
		`, quiz.assessmentID, o.questions); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO question_options (question_id, option_text, is_correct, sort_order)
			SELECT q.id, 'Pilihan ' || n, n = 1 + q.sort_order % 4, n
			FROM questions q, generate_series(1, 4) n WHERE q.assessment_id = $1
		`, quiz.assessmentID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			WITH u AS (
				INSERT INTO users (email, password_hash, full_name, category, status)
				SELECT $1 || '-' || n || '@loadtest.invalid', $2, 'Peserta Uji ' || n, 'internal', 'active'
				FROM generate_series(1, $3::int) n RETURNING id
			), r AS (
				INSERT INTO user_roles (user_id, role_id)
				SELECT u.id, roles.id FROM u, roles WHERE roles.code = 'learner'
			)
			INSERT INTO enrollments (user_id, course_id) SELECT id, $4 FROM u
		`, quiz.run, hash, o.users, quiz.courseID); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			SELECT o.id FROM question_options o JOIN questions q ON q.id = o.question_id
			WHERE q.assessment_id = $1 AND o.is_correct
		`, quiz.assessmentID)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		for _, id := range ids {
			quiz.correct[id] = true
		}
		return err
	})
	return quiz, err
}

// checkDrafts compares the autosaved answers in the database with what the
// server confirmed to each participant.
func checkDrafts(ctx context.Context, pool *pgxpool.Pool, learners []*learner) ([]string, error) {
	stored, err := loadAnswers(ctx, pool, "assessment_answer_drafts", learners)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, l := range learners {
		if l.failed == nil && !maps.Equal(stored[l.attemptID], l.saved) {
			problems = append(problems, fmt.Sprintf("peserta %d: autosave dikonfirmasi %d jawaban, tersimpan %d atau isinya berbeda", l.index+1, len(l.saved), len(stored[l.attemptID])))
		}
	}
	return problems, nil
}

// checkResults compares the graded attempts with what was submitted.
func checkResults(ctx context.Context, pool *pgxpool.Pool, quiz quizData, learners []*learner) ([]string, error) {
	stored, err := loadAnswers(ctx, pool, "assessment_answers", learners)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, `
		SELECT id, COALESCE(score, 0)::float8 FROM assessment_attempts WHERE assessment_id = $1 AND status = 'submitted'
	`, quiz.assessmentID)
	if err != nil {
		return nil, err
	}
	scores := map[int64]float64{}
	var id int64
	var score float64
	if _, err := pgx.ForEachRow(rows, []any{&id, &score}, func() error { scores[id] = score; return nil }); err != nil {
		return nil, err
	}
	var problems []string
	for _, l := range learners {
		if !l.submitted {
			continue
		}
		want := 0.0
		for _, opt := range l.answers {
			if quiz.correct[opt] {
				want++
			}
		}
		got, submitted := scores[l.attemptID]
		switch {
		case !submitted:
			problems = append(problems, fmt.Sprintf("peserta %d: kuis terkirim tetapi tidak tercatat selesai", l.index+1))
		case !maps.Equal(stored[l.attemptID], l.answers):
			problems = append(problems, fmt.Sprintf("peserta %d: jawaban tercatat berbeda dari yang dikirim", l.index+1))
		case got != want:
			problems = append(problems, fmt.Sprintf("peserta %d: skor %.2f, seharusnya %.2f", l.index+1, got, want))
		}
	}
	return problems, nil
}

// certificateResult describes the certificates issued after the submissions.
type certificateResult struct {
	expected, ready int
	took            time.Duration // from the last submission to the last PDF
	problems        []string
}

// waitCertificates waits until everyone who passed has a rendered PDF. The
// server renders on submission; its worker retries leftovers every minute.
func waitCertificates(ctx context.Context, pool *pgxpool.Pool, quiz quizData, learners []*learner) (certificateResult, error) {
	var res certificateResult
	for _, l := range learners {
		if l.submitted && l.passes {
			res.expected++
		}
	}
	began := time.Now()
	for {
		var issued int
		if err := pool.QueryRow(ctx, `
			SELECT COUNT(*)::int, COUNT(*) FILTER (WHERE c.pdf_status = 'generated')::int
			FROM certificates c JOIN enrollments e ON e.id = c.enrollment_id WHERE e.course_id = $1
		`, quiz.courseID).Scan(&issued, &res.ready); err != nil {
			return res, err
		}
		res.took = time.Since(began)
		if issued != res.expected && res.took > 5*time.Second || res.took > 3*time.Minute {
			res.problems = append(res.problems, fmt.Sprintf("sertifikat: %d peserta lulus, %d terbit, %d PDF jadi", res.expected, issued, res.ready))
			return res, nil
		}
		if issued == res.expected && res.ready == res.expected {
			return res, nil
		}
		if !sleep(ctx, 200*time.Millisecond) {
			return res, ctx.Err()
		}
	}
}

func loadAnswers(ctx context.Context, pool *pgxpool.Pool, table string, learners []*learner) (map[int64]map[int64]int64, error) {
	ids := make([]int64, 0, len(learners))
	for _, l := range learners {
		ids = append(ids, l.attemptID)
	}
	rows, err := pool.Query(ctx, `SELECT attempt_id, question_id, selected_option_id FROM `+table+` WHERE attempt_id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	stored := map[int64]map[int64]int64{}
	var attempt, question, option int64
	_, err = pgx.ForEachRow(rows, []any{&attempt, &question, &option}, func() error {
		if stored[attempt] == nil {
			stored[attempt] = map[int64]int64{}
		}
		stored[attempt][question] = option
		return nil
	})
	return stored, err
}

// watchLocks samples how many server transactions wait for the global audit
// chain lock (issue #24) until the returned function is called.
func watchLocks(ctx context.Context, pool *pgxpool.Pool, rec *recorder) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for sleep(ctx, 100*time.Millisecond) {
			var waiting int
			err := pool.QueryRow(ctx, strings.TrimSpace(`
				SELECT COUNT(*)::int FROM pg_stat_activity
				WHERE datname = current_database() AND wait_event_type = 'Lock' AND wait_event = 'advisory'
			`)).Scan(&waiting)
			if err == nil {
				rec.locks = append(rec.locks, waiting)
			}
		}
	}()
	return func() { cancel(); <-done }
}
