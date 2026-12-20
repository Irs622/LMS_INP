package report

import (
	"fmt"
	"strings"
	"time"
)

// parseDateRangeValidated parses the optional YYYY-MM-DD report filter dates
// in the application timezone. An empty date means "no bound"; a non-empty
// date that does not parse, or a from-date after the to-date, is an
// ErrValidation rather than a silently dropped filter. The returned to-bound
// is end-exclusive (midnight after ToDate), so ToDate itself is included.
func (s *Service) parseDateRangeValidated(fromStr, toStr string) (*time.Time, *time.Time, error) {
	loc := s.Location()
	var fromPtr, toPtr *time.Time
	var fromDate, toDate time.Time
	if v := strings.TrimSpace(fromStr); v != "" {
		t, err := time.ParseInLocation("2006-01-02", v, loc)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: tanggal mulai %q tidak valid, gunakan format YYYY-MM-DD", ErrValidation, v)
		}
		fromDate = t
		fromPtr = &t
	}
	if v := strings.TrimSpace(toStr); v != "" {
		t, err := time.ParseInLocation("2006-01-02", v, loc)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: tanggal selesai %q tidak valid, gunakan format YYYY-MM-DD", ErrValidation, v)
		}
		toDate = t
		endExclusive := t.AddDate(0, 0, 1)
		toPtr = &endExclusive
	}
	if fromPtr != nil && toPtr != nil && fromDate.After(toDate) {
		return nil, nil, fmt.Errorf("%w: tanggal mulai tidak boleh setelah tanggal selesai", ErrValidation)
	}
	return fromPtr, toPtr, nil
}
