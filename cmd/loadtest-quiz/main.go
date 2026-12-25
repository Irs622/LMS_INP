// Command loadtest-quiz simulates a class taking a quiz at the same time:
// log in, open the quiz, start together, answer with autosave, submit together,
// download the certificate. It behaves like the browser (static files, timer.js)
// and then checks in the database that every saved and submitted answer is
// really there and that everyone who passed got a certificate PDF.
//
// Audit rows can never be deleted, so it must not run against real data: it
// only accepts a TEST_DATABASE_URL whose database name ends in _test, and the
// server under test has to use that same database. scripts/loadtest-quiz.sh
// sets both up, behind the real nginx site configuration.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"inpartner-lms/internal/database"
	"inpartner-lms/internal/testdb"
)

type options struct {
	baseURL      string
	connect      string
	caFile       string
	tls          *tls.Config
	passRate     float64
	users        int
	questions    int
	think        time.Duration
	loginWindow  time.Duration
	startWindow  time.Duration
	submitWindow time.Duration
	maxP95       time.Duration
	browse       bool
}

func main() {
	var o options
	flag.StringVar(&o.baseURL, "url", "http://127.0.0.1:18080", "alamat server yang diuji")
	flag.StringVar(&o.connect, "connect", "", "host:port yang benar-benar dihubungi, apa pun nama host pada -url")
	flag.StringVar(&o.caFile, "ca", "", "berkas PEM sertifikat yang dipercaya untuk HTTPS")
	flag.Float64Var(&o.passRate, "pass", 0.7, "bagian peserta yang lulus dan mendapat sertifikat (0-1)")
	flag.IntVar(&o.users, "users", 100, "jumlah peserta serentak")
	flag.IntVar(&o.questions, "questions", 10, "jumlah soal (1-200)")
	flag.DurationVar(&o.think, "think", 4*time.Second, "rata-rata jeda antarjawaban")
	flag.DurationVar(&o.loginWindow, "login-window", 0, "rentang waktu login (0 = otomatis mengikuti batas 240 login/menit per IP)")
	flag.DurationVar(&o.startWindow, "start-window", 5*time.Second, "rentang waktu peserta menekan Mulai")
	flag.DurationVar(&o.submitWindow, "submit-window", 2*time.Second, "rentang waktu peserta menekan Kirim")
	flag.DurationVar(&o.maxP95, "max-p95", 2*time.Second, "batas p95 setiap langkah kuis agar dinyatakan lulus")
	flag.BoolVar(&o.browse, "browse", true, "simulasikan buka katalog dan materi belajar sebelum mulai kuis")
	check := flag.Bool("check", false, "hanya periksa bahwa TEST_DATABASE_URL aman dipakai, lalu keluar")
	flag.Parse()
	if *check {
		if err := testdb.Validate(os.Getenv("TEST_DATABASE_URL")); err != nil {
			fmt.Fprintln(os.Stderr, "GAGAL:", err)
			os.Exit(2)
		}
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ok, err := run(ctx, o)
	if err != nil {
		fmt.Fprintln(os.Stderr, "GAGAL:", err)
		os.Exit(2)
	}
	if !ok {
		os.Exit(1)
	}
}

func run(ctx context.Context, o options) (bool, error) {
	o.baseURL = strings.TrimRight(o.baseURL, "/")
	if u, err := url.Parse(o.baseURL); err != nil || u.Host == "" {
		return false, fmt.Errorf("-url %q tidak valid", o.baseURL)
	}
	if o.users < 1 || o.users > 5000 || o.questions < 1 || o.questions > 200 || o.think <= 0 ||
		o.passRate < 0 || o.passRate > 1 || o.loginWindow < 0 || o.startWindow < 0 || o.submitWindow < 0 {
		return false, fmt.Errorf("-users harus 1-5000, -questions 1-200, -pass 0-1, -think lebih dari 0, dan rentang waktu tidak negatif")
	}
	if o.loginWindow == 0 {
		o.loginWindow = time.Duration(o.users) * time.Minute / 200
	}
	if o.caFile != "" {
		pem, err := os.ReadFile(o.caFile)
		if err != nil {
			return false, err
		}
		o.tls = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: x509.NewCertPool()}
		if !o.tls.RootCAs.AppendCertsFromPEM(pem) {
			return false, fmt.Errorf("%s tidak berisi sertifikat PEM", o.caFile)
		}
	}
	dbURL := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if err := testdb.Validate(dbURL); err != nil {
		return false, err
	}
	pool, err := database.ConnectWithPoolConfig(ctx, dbURL, 3, 1)
	if err != nil {
		return false, err
	}
	defer pool.Close()

	quiz, err := seed(ctx, pool, o)
	if err != nil {
		return false, fmt.Errorf("siapkan data uji: %w", err)
	}
	rec := newRecorder()
	learners := make([]*learner, o.users)
	for i := range learners {
		learners[i] = newLearner(o, rec, quiz, i)
	}
	fmt.Printf("%d peserta, %d soal, jeda rata-rata %s, server %s\n", o.users, o.questions, o.think, o.baseURL)

	// Fail early, with a single login, when the server uses another database.
	if err := learners[0].login(ctx); err != nil {
		return false, fmt.Errorf("login percobaan gagal; pastikan server memakai database TEST_DATABASE_URL yang sama: %w", err)
	}

	// Each phase starts only when the previous one is done, so the class
	// really does start and submit together. A learner that fails drops out.
	phase := func(name string, window time.Duration, fn func(*learner, context.Context) error) {
		began := time.Now()
		var wg sync.WaitGroup
		for _, l := range learners {
			if l.failed != nil {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				if window > 0 && !sleep(ctx, rand.N(window)) {
					l.failed = ctx.Err()
					return
				}
				l.failed = fn(l, ctx)
			}()
		}
		wg.Wait()
		fmt.Printf("  %-22s %5.1f dtk\n", name, time.Since(began).Seconds())
	}

	phase("login", o.loginWindow, func(l *learner, ctx context.Context) error {
		if l.index == 0 {
			return nil // logged in above
		}
		return l.login(ctx)
	})
	if o.browse {
		phase("katalog & belajar", o.startWindow, (*learner).browseAndLearn)
	}
	quizBegan := time.Now()
	stopLocks := watchLocks(ctx, pool, rec)
	phase("mulai kuis", o.startWindow, (*learner).start)
	phase("menjawab + autosave", 0, (*learner).answer)
	draftProblems, err := checkDrafts(ctx, pool, learners)
	if err != nil {
		stopLocks()
		return false, fmt.Errorf("periksa jawaban tersimpan: %w", err)
	}
	phase("kirim jawaban", o.submitWindow, (*learner).submit)
	quizTook := time.Since(quizBegan)
	certs, err := waitCertificates(ctx, pool, quiz, learners)
	if err != nil {
		stopLocks()
		return false, fmt.Errorf("periksa sertifikat: %w", err)
	}
	phase("unduh sertifikat", o.submitWindow, (*learner).downloadCertificate)
	stopLocks()
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	finalProblems, err := checkResults(ctx, pool, quiz, learners)
	if err != nil {
		return false, fmt.Errorf("periksa hasil kuis: %w", err)
	}
	problems := append(append(draftProblems, finalProblems...), certs.problems...)
	return report(o, rec, learners, quizTook, certs, problems), nil
}

// sleep waits for d and reports false when ctx ends first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
