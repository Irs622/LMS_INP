package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

func testMFAKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatalf("random key: %v", err)
	}
	return key
}

func TestEncryptDecryptMFASecretRoundtripAndTamper(t *testing.T) {
	key := testMFAKey(t)
	otherKey := testMFAKey(t)
	secret := "JBSWY3DPEHPK3PXP"

	ct1, err := encryptMFASecret(key, secret)
	if err != nil {
		t.Fatalf("encrypt 1: %v", err)
	}
	ct2, err := encryptMFASecret(key, secret)
	if err != nil {
		t.Fatalf("encrypt 2: %v", err)
	}
	if bytes.Equal(ct1, ct2) {
		t.Fatal("encryptMFASecret must use a fresh random nonce every call")
	}

	got, err := decryptMFASecret(key, ct1)
	if err != nil || got != secret {
		t.Fatalf("decrypt roundtrip = (%q, %v), want (%q, nil)", got, err, secret)
	}
	if _, err := decryptMFASecret(otherKey, ct1); err == nil {
		t.Fatal("expected decryption with wrong key to fail")
	}

	tampered := append([]byte(nil), ct1...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := decryptMFASecret(key, tampered); err == nil {
		t.Fatal("expected tampered ciphertext to fail authentication tag check")
	}
	if _, err := decryptMFASecret(key, []byte("short")); err == nil {
		t.Fatal("expected short ciphertext to fail")
	}
}

func TestValidateTOTPCodeReplayAndSkew(t *testing.T) {
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      mfaIssuer,
		AccountName: "user@example.com",
		Period:      totpPeriodSeconds,
		Digits:      otp.DigitsSix,
		Algorithm:   otp.AlgorithmSHA1,
	})
	if err != nil {
		t.Fatalf("generate totp key: %v", err)
	}

	baseTime := time.Unix(1700000010, 0).UTC()
	codeNow, err := totp.GenerateCodeCustom(key.Secret(), baseTime, totp.ValidateOpts{
		Period:    totpPeriodSeconds,
		Digits:    otp.DigitsSix,
		Algorithm: otp.AlgorithmSHA1,
	})
	if err != nil {
		t.Fatalf("generate current code: %v", err)
	}

	step, ok := validateTOTPCode(key.Secret(), " "+codeNow+" ", baseTime, 0)
	if !ok || step <= 0 {
		t.Fatalf("expected valid TOTP code at baseTime, got (%d, %v)", step, ok)
	}
	if _, replayOK := validateTOTPCode(key.Secret(), codeNow, baseTime, step); replayOK {
		t.Fatal("reused TOTP code for already-recorded step must be rejected")
	}

	// Next period must succeed after recording previous step.
	nextTime := baseTime.Add(totpPeriodSeconds * time.Second)
	codeNext, err := totp.GenerateCodeCustom(key.Secret(), nextTime, totp.ValidateOpts{
		Period:    totpPeriodSeconds,
		Digits:    otp.DigitsSix,
		Algorithm: otp.AlgorithmSHA1,
	})
	if err != nil {
		t.Fatalf("generate next code: %v", err)
	}
	nextStep, nextOK := validateTOTPCode(key.Secret(), codeNext, nextTime, step)
	if !nextOK || nextStep != step+1 {
		t.Fatalf("expected next step %d to pass, got (%d, %v)", step+1, nextStep, nextOK)
	}

	// Malformed inputs must fail.
	for _, bad := range []string{"", "12345", "1234567", "abcdef", "12-345"} {
		if _, ok := validateTOTPCode(key.Secret(), bad, nextTime, 0); ok {
			t.Errorf("expected invalid code %q to fail", bad)
		}
	}
}

func TestRecoveryCodeFormatNormalizationAndHash(t *testing.T) {
	codes, hashes, err := generateRecoveryCodes(42, mfaRecoveryCodeCount)
	if err != nil {
		t.Fatalf("generateRecoveryCodes: %v", err)
	}
	if len(codes) != mfaRecoveryCodeCount || len(hashes) != mfaRecoveryCodeCount {
		t.Fatalf("got %d codes / %d hashes, want %d", len(codes), len(hashes), mfaRecoveryCodeCount)
	}

	seen := map[string]bool{}
	for i, c := range codes {
		if seen[c] {
			t.Fatalf("duplicate recovery code %q", c)
		}
		seen[c] = true
		if len(c) != 9 || c[4] != '-' {
			t.Fatalf("unexpected recovery code display format %q", c)
		}
		norm := normalizeRecoveryCode(" " + strings.ToLower(strings.ReplaceAll(c, "-", " ")) + " ")
		if len(norm) != 8 {
			t.Fatalf("normalized length = %d (%q), want 8", len(norm), norm)
		}
		if hashRecoveryCode(42, norm) != hashes[i] {
			t.Fatalf("hash mismatch for %q", c)
		}
		if hashRecoveryCode(43, norm) == hashes[i] {
			t.Fatalf("recovery code hash must be scoped per user ID")
		}
	}
}

func TestMFATemplatesDesignAndSecurity(t *testing.T) {
	now := time.Now().UTC()
	setup := &MFASetupData{
		Secret:    "JBSWY3DPEHPK3PXP",
		QRDataURI: "data:image/png;base64,iVBORw0KGgo=",
	}

	cases := []struct {
		name string
		html func() string
		want []string
	}{
		{
			name: "login_mfa",
			html: func() string {
				var buf bytes.Buffer
				if err := LoginMFAPage("Kode salah").Render(context.Background(), &buf); err != nil {
					t.Fatal(err)
				}
				return buf.String()
			},
			want: []string{`action="/login/mfa"`, `name="csrf_token"`, `name="code"`, "Kode salah"},
		},
		{
			name: "mfa_settings_setup",
			html: func() string {
				var buf bytes.Buffer
				st := MFAStatus{Configured: true, PendingSetup: true}
				if err := MFASettingsPage(st, setup, nil, "", "Scan QR").Render(context.Background(), &buf); err != nil {
					t.Fatal(err)
				}
				return buf.String()
			},
			want: []string{`action="/profile/mfa/confirm"`, `alt="Kode QR TOTP untuk aplikasi autentikator"`, `src="data:image/png;base64,`, "JBSWY3DPEHPK3PXP", "Scan QR"},
		},
		{
			name: "mfa_settings_enabled_with_recovery",
			html: func() string {
				var buf bytes.Buffer
				st := MFAStatus{Configured: true, Enabled: true, ConfirmedAt: &now, RemainingRecoveryCodes: 8}
				if err := MFASettingsPage(st, nil, []string{"ABCD-2345", "WXYZ-6789"}, "", "Aktif").Render(context.Background(), &buf); err != nil {
					t.Fatal(err)
				}
				return buf.String()
			},
			want: []string{`action="/profile/mfa/recovery-codes"`, `action="/profile/mfa/disable"`, "ABCD-2345", "WXYZ-6789"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			html := tc.html()
			for _, w := range tc.want {
				if !strings.Contains(html, w) {
					t.Errorf("%s missing %q", tc.name, w)
				}
			}
			for _, banned := range []string{"style=", "\u2014", "<script>"} {
				if strings.Contains(html, banned) {
					t.Errorf("%s contains forbidden token %q", tc.name, banned)
				}
			}
			// Every script tag rendered via layout must load an external asset via src=.
			scriptRe := regexp.MustCompile(`<script\b([^>]*)>`)
			for _, m := range scriptRe.FindAllStringSubmatch(html, -1) {
				if !strings.Contains(m[1], `src="`) {
					t.Errorf("%s contains inline <script%s>", tc.name, m[1])
				}
			}
		})
	}
}
