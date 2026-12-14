package loginhelper

import "testing"

func TestLoginURLAllowlistAndOriginChecks(t *testing.T) {
	allowed := []string{
		"https://spinsha.re/login",
		"https://spinsha.re/user/123",
		"https://discord.com/oauth2/authorize",
		"https://challenges.cloudflare.com/cdn-cgi/challenge",
	}
	for _, u := range allowed {
		if !IsAllowedLoginURL(u) {
			t.Errorf("expected allowed login URL %q", u)
		}
	}

	blocked := []string{
		"",
		"http://spinsha.re/login",
		"javascript:alert(1)",
		"file:///C:/Windows/win.ini",
		"data:text/html,hi",
		"ms-settings:privacy",
		"https://evilspinsha.re/login",
		"https://spinsha.re.evil.com/login",
		"https://example.com/",
		"https://user:pass@spinsha.re/login",
	}
	for _, u := range blocked {
		if IsAllowedLoginURL(u) {
			t.Errorf("expected blocked login URL %q", u)
		}
	}

	if !IsSpinShareOrigin("https://spinsha.re/user/1") {
		t.Fatal("expected https://spinsha.re origin to pass")
	}
	for _, bad := range []string{"http://spinsha.re/", "https://discord.com/", "https://evilspinsha.re/", "https://spinsha.re:8443/"} {
		if IsSpinShareOrigin(bad) {
			t.Errorf("expected non-spinsha.re origin %q to fail", bad)
		}
	}
}
