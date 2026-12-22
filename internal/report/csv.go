package report

import (
	"context"
	"encoding/csv"
	"fmt"
	"inpartner-lms/internal/config"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode"

	"inpartner-lms/internal/audit"
)

// SanitizeCSVCell prevents CSV formula injection by prefixing risky leading characters with a single quote.
func SanitizeCSVCell(s string) string {
	if s == "" {
		return ""
	}
	// Strip every leading whitespace/control character (space, tab, CR, LF,
	// VT, FF, unicode spaces) before deciding: spreadsheet apps skip them
	// and would still evaluate a following formula character.
	trimmed := strings.TrimLeftFunc(s, unicode.IsSpace)
	if trimmed != s && len(trimmed) > 0 {
		switch trimmed[0] {
		case '=', '+', '-', '@', '\t', '\r', '\n':
			return "'" + s
		}
		// Leading tab/CR/LF alone is also neutralized.
		if s[0] == '\t' || s[0] == '\r' || s[0] == '\n' {
			return "'" + s
		}
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r', '\n':
		return "'" + s
	}
	return s
}

// csvReportWriter streams enrollment report rows as CSV, writing the header
// exactly once so callers can feed it chunk by chunk (see ExportEnrollmentsCSV)
// without duplicating the header or holding every row in memory.
type csvReportWriter struct {
	cw  *csv.Writer
	loc *time.Location
}

func newCSVReportWriter(w io.Writer, loc *time.Location) *csvReportWriter {
	if loc == nil {
		loc = config.DefaultLocation()
	}
	return &csvReportWriter{cw: csv.NewWriter(w), loc: loc}
}

func (c *csvReportWriter) writeHeader() error {
	header := []string{
		"ID Enrollment",
		"Nama Peserta",
		"Email",
		"Kategori",
		"Organisasi",
		"Kode Kursus",
		"Judul Kursus",
		"Status Enrollment",
		"Tanggal Daftar",
		"Tanggal Selesai",
		"Nomor Sertifikat",
		"Status Sertifikat",
	}
	return c.cw.Write(header)
}

// writeRows appends rows without a header and flushes, so streaming callers
// surface write errors per chunk instead of only at the very end.
func (c *csvReportWriter) writeRows(rows []EnrollmentReportRow) error {
	for _, r := range rows {
		completedStr := ""
		if r.CompletedAt != nil {
			completedStr = r.CompletedAt.In(c.loc).Format("2006-01-02 15:04")
		}
		record := []string{
			strconv.FormatInt(r.EnrollmentID, 10),
			SanitizeCSVCell(r.UserName),
			SanitizeCSVCell(r.UserEmail),
			SanitizeCSVCell(r.UserCategory),
			SanitizeCSVCell(r.OrganizationName),
			SanitizeCSVCell(r.CourseCode),
			SanitizeCSVCell(r.CourseTitle),
			SanitizeCSVCell(r.Status),
			r.EnrolledAt.In(c.loc).Format("2006-01-02 15:04"),
			completedStr,
			SanitizeCSVCell(r.CertificateNumber),
			SanitizeCSVCell(r.CertificateStatus),
		}
		if err := c.cw.Write(record); err != nil {
			return err
		}
	}
	c.cw.Flush()
	return c.cw.Error()
}

// flush pushes any buffered CSV (e.g. a lone header) to the underlying writer.
func (c *csvReportWriter) flush() error {
	c.cw.Flush()
	return c.cw.Error()
}

// WriteReportCSVIn serializes enrollment report rows with timestamps rendered
// in loc, regardless of the host timezone.
func WriteReportCSVIn(w io.Writer, rows []EnrollmentReportRow, loc *time.Location) error {
	c := newCSVReportWriter(w, loc)
	if err := c.writeHeader(); err != nil {
		return err
	}
	return c.writeRows(rows)
}

// exportChunkSize bounds how many enrollment rows one export page loads into
// memory at a time.
const exportChunkSize = 1000

// ExportMaxRows caps one export; larger result sets must narrow the filter.
// This bounds PII exfiltration volume per request and is audited.
const ExportMaxRows = 10000

// ExportEnrollmentsCSV streams ALL filtered enrollment report rows as CSV
// (formula-injection sanitized) using keyset pagination on
// (enrolled_at, id): unlike OFFSET paging, rows inserted during the export
// cannot shift already-exported rows into a later chunk (duplicates) or push
// rows past the cursor (skips), and no COUNT(*) runs per chunk. The first
// chunk is fetched before anything is written, so a validation or query error
// on chunk 1 leaves w untouched; a later error returns after partial output.
func (s *Service) ExportEnrollmentsCSV(ctx context.Context, actorID int64, f ReportFilter, w io.Writer, ip string) (int, error) {
	fromTime, toTime, err := s.parseDateRangeValidated(f.FromDate, f.ToDate)
	if err != nil {
		return 0, err
	}
	status, err := normalizeEnrollStatus(f.Status)
	if err != nil {
		return 0, err
	}
	var total int
	if err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*)::int FROM enrollments e
		WHERE ($1::bigint = 0 OR e.course_id = $1)
		  AND ($2 = 'all' OR e.status = $2)
		  AND ($3::timestamptz IS NULL OR e.enrolled_at >= $3)
		  AND ($4::timestamptz IS NULL OR e.enrolled_at < $4)
	`, f.CourseID, status, fromTime, toTime).Scan(&total); err != nil {
		return 0, fmt.Errorf("count enrollment export: %w", err)
	}
	if total > ExportMaxRows {
		return 0, fmt.Errorf("%w: ekspor %d baris melebihi batas %d; persempit filter kursus/status/tanggal", ErrValidation, total, ExportMaxRows)
	}
	// Fail closed BEFORE streaming any CSV bytes: if the audit intent cannot
	// be recorded, no PII leaves the server.
	if err := audit.Write(ctx, s.pool, audit.Entry{
		ActorUserID: &actorID,
		Action:      "report.enrollments_export_started",
		EntityType:  "enrollment_report",
		Metadata:    map[string]any{"course_id": f.CourseID, "status": status, "planned_rows": total},
		IPAddress:   ip,
	}); err != nil {
		return 0, fmt.Errorf("audit export intent: %w", err)
	}
	const chunkQ = `
		SELECT e.id, u.full_name, u.email, u.category, u.organization_name,
		       c.code, c.title, e.status, e.enrolled_at, e.completed_at,
		       COALESCE(cert.certificate_number, ''), COALESCE(cert.status, '')
		FROM enrollments e
		JOIN users u ON u.id = e.user_id
		JOIN courses c ON c.id = e.course_id
		LEFT JOIN certificates cert ON cert.enrollment_id = e.id
		WHERE ($1::bigint = 0 OR e.course_id = $1)
		  AND ($2 = 'all' OR e.status = $2)
		  AND ($3::timestamptz IS NULL OR e.enrolled_at >= $3)
		  AND ($4::timestamptz IS NULL OR e.enrolled_at < $4)
		  AND ($5::timestamptz IS NULL OR (e.enrolled_at, e.id) < ($5, $6))
		ORDER BY e.enrolled_at DESC, e.id DESC
		LIMIT $7
	`
	cw := newCSVReportWriter(w, s.Location())
	exported := 0
	var streamErr error
	defer func() {
		outcome := "completed"
		if streamErr != nil {
			if ctx.Err() != nil {
				outcome = "disconnected"
			} else {
				outcome = "error"
			}
		}
		auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = audit.Write(auditCtx, s.pool, audit.Entry{
			ActorUserID: &actorID,
			Action:      "report.enrollments_exported",
			EntityType:  "enrollment_report",
			Metadata:    map[string]any{"course_id": f.CourseID, "status": status, "rows": exported, "outcome": outcome},
			IPAddress:   ip,
		})
	}()
	var cursorTime *time.Time
	var cursorID int64
	for first := true; ; first = false {
		rows, err := s.pool.Query(ctx, chunkQ, f.CourseID, status, fromTime, toTime, cursorTime, cursorID, exportChunkSize)
		if err != nil {
			streamErr = fmt.Errorf("export enrollment report chunk: %w", err)
			return exported, streamErr
		}
		var chunk []EnrollmentReportRow
		for rows.Next() {
			var r EnrollmentReportRow
			if err := rows.Scan(
				&r.EnrollmentID, &r.UserName, &r.UserEmail, &r.UserCategory, &r.OrganizationName,
				&r.CourseCode, &r.CourseTitle, &r.Status, &r.EnrolledAt, &r.CompletedAt,
				&r.CertificateNumber, &r.CertificateStatus,
			); err != nil {
				rows.Close()
				streamErr = fmt.Errorf("scan enrollment export row: %w", err)
				return exported, streamErr
			}
			chunk = append(chunk, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			streamErr = fmt.Errorf("export enrollment report chunk: %w", err)
			return exported, streamErr
		}
		if first {
			if err := cw.writeHeader(); err != nil {
				streamErr = err
				return exported, err
			}
		}
		if err := cw.writeRows(chunk); err != nil {
			streamErr = err
			return exported, err
		}
		exported += len(chunk)
		if len(chunk) < exportChunkSize {
			break
		}
		last := chunk[len(chunk)-1]
		cursorTime = &last.EnrolledAt
		cursorID = last.EnrollmentID
	}
	if err := cw.flush(); err != nil {
		streamErr = err
		return exported, err
	}
	return exported, nil
}
