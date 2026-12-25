package main

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"io"
	"maps"
	"math/rand/v2"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Names of the measured steps, in report order.
const (
	opLogin    = "Login (POST)"
	opPage     = "Halaman biasa"
	opCatalog  = "Buka katalog"
	opLearn    = "Buka materi"
	opStatic   = "Berkas statis"
	opStart    = "Mulai kuis"
	opQuiz     = "Buka lembar soal"
	opAutosave = "Autosave jawaban"
	opSubmit   = "Kirim jawaban"
	opResult   = "Lihat hasil"
	opPDF      = "Unduh sertifikat"
)

const (
	autosaveDebounce = 800 * time.Millisecond // timer.js scheduleAutosave
	autosaveRetry    = 5 * time.Second        // timer.js scheduleRetry
	autosaveTries    = 6
)

var (
	csrfRe  = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)
	assetRe = regexp.MustCompile(`(?:src|href)="(/static/[^"]+)"`)
	pdfRe   = regexp.MustCompile(`href="(/certificates/\d+/download)"`)
	radioRe = regexp.MustCompile(`name="q_(\d+)" value="(\d+)"`)
)

// learner is one participant with their own cookies and connections.
type learner struct {
	index     int
	o         options
	rec       *recorder
	quiz      quizData
	client    *http.Client
	csrf      string
	attemptID int64
	choices   map[int64][]int64 // question -> options, as shown on the page
	order     []int64           // questions in page order
	answers   map[int64]int64   // what the participant has selected
	saved     map[int64]int64   // the last set the server confirmed
	assets    sync.Map          // static files already in the browser cache
	passes    bool              // meant to pass and earn a certificate
	submitted bool              // the server accepted the submission
	failed    error
}

func newLearner(o options, rec *recorder, quiz quizData, index int) *learner {
	jar, _ := cookiejar.New(nil) // never fails without options
	transport := &http.Transport{
		// What a browser opens to one HTTP/1.1 host; HTTPS uses HTTP/2.
		MaxConnsPerHost: 6, MaxIdleConnsPerHost: 6, IdleConnTimeout: 90 * time.Second,
		TLSClientConfig: o.tls.Clone(), ForceAttemptHTTP2: true,
	}
	if o.connect != "" {
		transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, o.connect)
		}
	}
	return &learner{
		index: index, o: o, rec: rec, quiz: quiz,
		passes:  float64(index) < o.passRate*float64(o.users),
		answers: map[int64]int64{}, saved: map[int64]int64{},
		client: &http.Client{
			Jar:       jar,
			Timeout:   30 * time.Second,
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse // every step is measured on its own
			},
		},
	}
}

// do sends one request, records its latency, and returns the body and the
// redirect target. Any status other than want is an error.
func (l *learner) do(ctx context.Context, op, method, path string, want int, contentType string, body []byte) (string, string, error) {
	req, err := http.NewRequestWithContext(ctx, method, l.o.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return "", "", err
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Origin", l.o.baseURL)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	began := time.Now()
	res, err := l.client.Do(req)
	if err != nil {
		l.rec.add(op, time.Since(began), "koneksi gagal atau timeout")
		return "", "", fmt.Errorf("%s: %w", op, err)
	}
	defer func() { _ = res.Body.Close() }()
	page, err := io.ReadAll(res.Body)
	took := time.Since(began)
	if err != nil {
		l.rec.add(op, took, "respons terputus")
		return "", "", fmt.Errorf("%s: %w", op, err)
	}
	if res.StatusCode != want {
		l.rec.add(op, took, "HTTP "+strconv.Itoa(res.StatusCode))
		return "", "", fmt.Errorf("%s: HTTP %d, seharusnya %d", op, res.StatusCode, want)
	}
	l.rec.add(op, took, "")
	return string(page), res.Header.Get("Location"), nil
}

func (l *learner) get(ctx context.Context, op, path string) (string, error) {
	page, _, err := l.do(ctx, op, http.MethodGet, path, http.StatusOK, "", nil)
	if err != nil {
		return "", err
	}
	if m := csrfRe.FindStringSubmatch(page); m != nil {
		l.csrf = m[1]
	}
	return page, l.loadAssets(ctx, page)
}

// loadAssets fetches the page's static files that are not cached yet, at the
// same time like a browser does.
func (l *learner) loadAssets(ctx context.Context, page string) error {
	var wg sync.WaitGroup
	var failed atomic.Pointer[error]
	for _, m := range assetRe.FindAllStringSubmatch(page, -1) {
		if _, cached := l.assets.LoadOrStore(m[1], true); cached {
			continue
		}
		wg.Go(func() {
			if _, _, err := l.do(ctx, opStatic, http.MethodGet, html.UnescapeString(m[1]), http.StatusOK, "", nil); err != nil {
				failed.Store(&err)
			}
		})
	}
	wg.Wait()
	if err := failed.Load(); err != nil {
		return *err
	}
	return nil
}

func (l *learner) postForm(ctx context.Context, op, path string, form url.Values) (string, error) {
	form.Set("csrf_token", l.csrf)
	_, location, err := l.do(ctx, op, http.MethodPost, path, http.StatusSeeOther, "application/x-www-form-urlencoded", []byte(form.Encode()))
	return location, err
}

func (l *learner) login(ctx context.Context) error {
	if _, err := l.get(ctx, opPage, "/login"); err != nil {
		return err
	}
	if _, err := l.postForm(ctx, opLogin, "/login", url.Values{"email": {l.quiz.email(l.index)}, "password": {l.quiz.secret}}); err != nil {
		return err
	}
	_, err := l.get(ctx, opPage, "/dashboard")
	return err
}

func (l *learner) browseAndLearn(ctx context.Context) error {
	if _, err := l.get(ctx, opCatalog, "/courses"); err != nil {
		return err
	}
	if _, err := l.get(ctx, opCatalog, "/courses/"+l.quiz.courseSlug); err != nil {
		return err
	}
	_, err := l.get(ctx, opLearn, fmt.Sprintf("/learn/courses/%d/lessons/%d", l.quiz.courseID, l.quiz.lessonID))
	return err
}

func (l *learner) start(ctx context.Context) error {
	overview := fmt.Sprintf("/learn/courses/%d/assessments/%d", l.quiz.courseID, l.quiz.assessmentID)
	if _, err := l.get(ctx, opPage, overview); err != nil {
		return err
	}
	location, err := l.postForm(ctx, opStart, overview+"/start", url.Values{})
	if err != nil {
		return err
	}
	l.attemptID, err = strconv.ParseInt(strings.TrimPrefix(location, "/learn/attempts/"), 10, 64)
	if err != nil {
		return fmt.Errorf("%s: alamat lembar soal tidak dikenali: %q", opStart, location)
	}
	page, err := l.get(ctx, opQuiz, location)
	if err != nil {
		return err
	}
	l.order, l.choices = parseQuiz(page)
	if len(l.order) != l.o.questions {
		return fmt.Errorf("%s: terbaca %d soal, seharusnya %d", opQuiz, len(l.order), l.o.questions)
	}
	return nil
}

func parseQuiz(page string) (order []int64, choices map[int64][]int64) {
	choices = map[int64][]int64{}
	for _, m := range radioRe.FindAllStringSubmatch(page, -1) {
		q, _ := strconv.ParseInt(m[1], 10, 64)
		opt, _ := strconv.ParseInt(m[2], 10, 64)
		if choices[q] == nil {
			order = append(order, q)
		}
		choices[q] = append(choices[q], opt)
	}
	return order, choices
}

// answer selects an option for every question on the participant's own
// schedule, sometimes changing an earlier one. A slow server does not slow the
// participant down: answers picked meanwhile go into the next autosave.
func (l *learner) answer(ctx context.Context) error {
	type click struct {
		at       time.Time
		question int64
	}
	var clicks []click
	at := time.Now()
	for i, q := range l.order {
		at = at.Add(jitter(l.o.think))
		clicks = append(clicks, click{at, q})
		if rand.IntN(5) == 0 {
			at = at.Add(jitter(l.o.think) / 2)
			clicks = append(clicks, click{at, l.order[rand.IntN(i+1)]})
		}
	}
	for len(clicks) > 0 {
		if !sleep(ctx, time.Until(clicks[0].at)+autosaveDebounce) {
			return ctx.Err()
		}
		for len(clicks) > 0 && !clicks[0].at.After(time.Now()) {
			q := clicks[0].question
			clicks = clicks[1:]
			// A first pick may be anything; the last one decides the score.
			last := !slices.ContainsFunc(clicks, func(c click) bool { return c.question == q })
			l.answers[q] = l.pick(q, last)
		}
		if err := l.autosave(ctx); err != nil {
			return err
		}
	}
	return nil
}

// pick chooses an option at random, or the one this participant will be graded
// on: right for those who should pass, wrong for the others.
func (l *learner) pick(question int64, final bool) int64 {
	options := slices.Clone(l.choices[question])
	if final {
		options = slices.DeleteFunc(options, func(opt int64) bool { return l.quiz.correct[opt] != l.passes })
	}
	return options[rand.IntN(len(options))]
}

// jitter returns a duration between half and one and a half times d.
func jitter(d time.Duration) time.Duration { return d/2 + rand.N(d) }

// autosave sends the whole answer set as multipart, like fetch with FormData,
// and retries like the page does.
func (l *learner) autosave(ctx context.Context) error {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	_ = form.WriteField("csrf_token", l.csrf) // writing to a buffer cannot fail
	for q, opt := range l.answers {
		_ = form.WriteField(fmt.Sprintf("q_%d", q), strconv.FormatInt(opt, 10))
	}
	_ = form.Close()
	path := fmt.Sprintf("/learn/attempts/%d/autosave", l.attemptID)
	for try := 1; ; try++ {
		_, _, err := l.do(ctx, opAutosave, http.MethodPost, path, http.StatusOK, form.FormDataContentType(), body.Bytes())
		if err == nil {
			l.saved = maps.Clone(l.answers)
			return nil
		}
		if try == autosaveTries || !sleep(ctx, autosaveRetry) {
			return err
		}
	}
}

func (l *learner) submit(ctx context.Context) error {
	form := url.Values{}
	for q, opt := range l.answers {
		form.Set(fmt.Sprintf("q_%d", q), strconv.FormatInt(opt, 10))
	}
	location, err := l.postForm(ctx, opSubmit, fmt.Sprintf("/learn/attempts/%d/submit", l.attemptID), form)
	if err != nil {
		return err
	}
	l.submitted = true
	_, err = l.get(ctx, opResult, location)
	return err
}

// downloadCertificate opens "Sertifikat Saya" and downloads the PDF.
func (l *learner) downloadCertificate(ctx context.Context) error {
	if !l.passes {
		return nil
	}
	page, err := l.get(ctx, opPage, "/my-certificates")
	if err != nil {
		return err
	}
	link := pdfRe.FindStringSubmatch(page)
	if link == nil {
		return fmt.Errorf("%s: tombol unduh tidak ada di halaman Sertifikat Saya", opPDF)
	}
	pdf, _, err := l.do(ctx, opPDF, http.MethodGet, link[1], http.StatusOK, "", nil)
	if err == nil && !strings.HasPrefix(pdf, "%PDF-") {
		err = fmt.Errorf("%s: yang diterima bukan PDF", opPDF)
	}
	return err
}
