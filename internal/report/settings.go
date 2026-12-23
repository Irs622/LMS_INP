package report

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"inpartner-lms/internal/audit"
	"inpartner-lms/internal/auth"
	"inpartner-lms/internal/database"
	"strconv"
	"strings"
	"time"
)

// ListSettings returns all system_settings ordered by key.
func (s *Service) ListSettings(ctx context.Context) ([]SystemSetting, error) {
	rows, err := s.pool.Query(ctx, `SELECT key, value, description, updated_at FROM system_settings ORDER BY key ASC`)
	if err != nil {
		return nil, fmt.Errorf("list system settings: %w", err)
	}
	defer rows.Close()

	var list []SystemSetting
	for rows.Next() {
		var st SystemSetting
		if err := rows.Scan(&st.Key, &st.Value, &st.Description, &st.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan system setting: %w", err)
		}
		list = append(list, st)
	}
	return list, rows.Err()
}

var allowedSettingKeys = map[string]bool{
	"org_name":                    true,
	"app_name":                    true,
	"certificate_number_prefix":   true,
	"certificate_signatory_name":  true,
	"certificate_signatory_title": true,
	"max_upload_size_mb":          true,
}

// UpdateSettings validates and updates allowed system_settings keys atomically with audit logging.
// Actor re-authentication is mandatory at the service boundary: a
// hijacked super-admin session alone must not change system settings,
// whoever the caller is. (Cheap value validation runs first so invalid
// input is rejected without a password check.)
func (s *Service) UpdateSettings(ctx context.Context, actorID int64, values map[string]string, ip, actorPassword string) error {
	cleaned := make(map[string]string)
	for k, raw := range values {
		if !allowedSettingKeys[k] {
			continue
		}
		v := strings.TrimSpace(raw)
		if v == "" {
			return fmt.Errorf("%w: nilai pengaturan %q tidak boleh kosong", ErrValidation, k)
		}
		if k == "certificate_number_prefix" && !isValidCertPrefix(v) {
			return fmt.Errorf("%w: prefix nomor sertifikat hanya boleh berisi huruf, angka, '/', '-', atau '_' (1-32 karakter)", ErrValidation)
		}
		if strings.ContainsAny(v, "\r\n\t") {
			return fmt.Errorf("%w: nilai pengaturan %q tidak boleh mengandung baris baru/tab", ErrValidation, k)
		}
		maxLen := map[string]int{
			"org_name": 150, "app_name": 150,
			"certificate_signatory_name": 150, "certificate_signatory_title": 100,
		}[k]
		if maxLen > 0 && len([]rune(v)) > maxLen {
			return fmt.Errorf("%w: nilai pengaturan %q maksimal %d karakter", ErrValidation, k, maxLen)
		}
		if k == "max_upload_size_mb" {
			mb, err := strconv.Atoi(v)
			if err != nil || mb < 1 || mb > 50 {
				return fmt.Errorf("%w: batas ukuran unggahan harus antara 1 hingga 50 MB", ErrValidation)
			}
			v = strconv.Itoa(mb)
		}
		cleaned[k] = v
	}
	if len(cleaned) == 0 {
		return fmt.Errorf("%w: tidak ada pengaturan yang diubah", ErrValidation)
	}
	if err := auth.VerifyActorPassword(ctx, s.pool, actorID, actorPassword, ip); err != nil {
		return fmt.Errorf("%w: %s", ErrValidation, auth.ReauthFailureMessage(err, "kata sandi Anda tidak sesuai; pengaturan tidak diubah"))
	}

	err := database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		const updQ = `
			UPDATE system_settings
			SET value = $1, updated_by = $2, updated_at = NOW()
			WHERE key = $3
		`
		for k, v := range cleaned {
			tag, err := tx.Exec(ctx, updQ, v, actorID, k)
			if err != nil {
				return fmt.Errorf("update setting %s: %w", k, err)
			}
			// A missing seed row must not look like a successful update:
			// fail so the transaction (including the audit entry below)
			// rolls back instead of recording a change that never happened.
			if tag.RowsAffected() != 1 {
				return fmt.Errorf("%w: pengaturan %q tidak ditemukan di basis data", ErrValidation, k)
			}
		}

		return audit.Write(ctx, tx, audit.Entry{
			ActorUserID: &actorID,
			Action:      "system_settings.updated",
			EntityType:  "system_settings",
			Metadata:    map[string]any{"keys": keysList(cleaned)},
			IPAddress:   ip,
		})
	})
	if err == nil {
		s.brandingMu.Lock()
		s.brandingExpiry = time.Time{}
		s.brandingMu.Unlock()
	}
	return err
}

func isValidCertPrefix(s string) bool {
	if len(s) < 1 || len(s) > 32 || strings.Contains(s, "..") {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '/' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func keysList(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
