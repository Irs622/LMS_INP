package main

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// recorder collects latencies and errors per step.
type recorder struct {
	mu     sync.Mutex
	took   map[string][]time.Duration
	errors map[string]map[string]int
	locks  []int // waiting transactions per sample; written by watchLocks only
}

func newRecorder() *recorder {
	return &recorder{took: map[string][]time.Duration{}, errors: map[string]map[string]int{}}
}

func (r *recorder) add(op string, d time.Duration, problem string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.took[op] = append(r.took[op], d)
	if problem != "" {
		if r.errors[op] == nil {
			r.errors[op] = map[string]int{}
		}
		r.errors[op][problem]++
	}
}

// percentile returns the nearest-rank percentile of sorted values.
func percentile[T any](sorted []T, p float64) T {
	var zero T
	if len(sorted) == 0 {
		return zero
	}
	return sorted[max(0, int(math.Ceil(p/100*float64(len(sorted))))-1)]
}

// report prints the measurements and returns whether the run passed.
func report(o options, rec *recorder, learners []*learner, quizTook time.Duration, certs certificateResult, problems []string) bool {
	var reasons []string
	quizRequests := 0
	fmt.Printf("\n%-20s %8s %6s %9s %9s %9s %9s\n", "Langkah", "Jumlah", "Gagal", "p50", "p95", "p99", "Terlama")
	for _, op := range []string{opLogin, opPage, opCatalog, opLearn, opStatic, opStart, opQuiz, opAutosave, opSubmit, opResult, opPDF} {
		took := rec.took[op]
		if len(took) == 0 && len(rec.errors[op]) == 0 {
			continue
		}
		slices.Sort(took)
		failed := 0
		for _, n := range rec.errors[op] {
			failed += n
		}
		ms := func(d time.Duration) string { return fmt.Sprintf("%d ms", d.Milliseconds()) }
		p95 := percentile(took, 95)
		fmt.Printf("%-20s %8d %6d %9s %9s %9s %9s\n", op, len(took), failed,
			ms(percentile(took, 50)), ms(p95), ms(percentile(took, 99)), ms(percentile(took, 100)))
		if failed > 0 {
			reasons = append(reasons, fmt.Sprintf("%s: %d permintaan gagal (%s)", op, failed, describe(rec.errors[op])))
		}
		if op == opLogin || op == opPage || op == opCatalog || op == opLearn || op == opStatic || op == opPDF {
			continue
		}
		quizRequests += len(took)
		if p95 > o.maxP95 {
			reasons = append(reasons, fmt.Sprintf("%s: p95 %s melewati batas %s", op, ms(p95), ms(o.maxP95)))
		}
	}

	finished := 0
	var firstFailure error
	for _, l := range learners {
		if l.failed == nil {
			finished++
		} else if firstFailure == nil {
			firstFailure = fmt.Errorf("peserta %d: %w", l.index+1, l.failed)
		}
	}
	if firstFailure != nil {
		reasons = append(reasons, fmt.Sprintf("%d peserta tidak selesai, contoh %v", len(learners)-finished, firstFailure))
	}
	if len(problems) > 0 {
		reasons = append(reasons, fmt.Sprintf("%d data tidak cocok, contoh %s", len(problems), problems[0]))
	}

	slices.Sort(rec.locks)
	fmt.Printf("\nPeserta selesai            : %d dari %d\n", finished, len(learners))
	fmt.Printf("Jawaban dan skor cocok     : %s\n", map[bool]string{true: "ya, diperiksa di database", false: "TIDAK"}[len(problems) == 0 && finished > 0])
	fmt.Printf("Sertifikat PDF             : %d dari %d jadi, %.1f dtk setelah pengiriman terakhir\n", certs.ready, certs.expected, certs.took.Seconds())
	fmt.Printf("Permintaan kuis per detik  : %.1f (rata-rata)\n", float64(quizRequests)/quizTook.Seconds())
	fmt.Printf("Antrean kunci audit (#24)  : p95 %d, terbanyak %d transaksi (%d sampel)\n",
		percentile(rec.locks, 95), percentile(rec.locks, 100), len(rec.locks))
	if len(reasons) > 0 {
		fmt.Println("\nHASIL: TIDAK LULUS")
		for _, r := range reasons {
			fmt.Println("  -", r)
		}
		return false
	}
	fmt.Printf("\nHASIL: LULUS (tanpa kegagalan, p95 setiap langkah kuis di bawah %s)\n", o.maxP95)
	return true
}

func describe(errors map[string]int) string {
	parts := make([]string, 0, len(errors))
	for problem, n := range errors {
		parts = append(parts, fmt.Sprintf("%s: %d", problem, n))
	}
	sort.Strings(parts)
	return strings.Join(parts, ", ")
}
