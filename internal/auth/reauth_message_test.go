package auth

import "testing"

func TestReauthFailureMessage(t *testing.T) {
	const wrong = "kata sandi Anda tidak sesuai"
	if got := ReauthFailureMessage(ErrInvalidCredentials, wrong); got != wrong {
		t.Errorf("wrong password message = %q", got)
	}
	if got := ReauthFailureMessage(ErrReauthRateLimited, wrong); got != ErrReauthRateLimited.Error() {
		t.Errorf("rate limited message = %q", got)
	}
}
