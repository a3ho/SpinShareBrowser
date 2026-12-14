package winutil

import (
	"bytes"
	"strings"
	"testing"
)

func TestValidateExternalURL(t *testing.T) {
	valid := []string{
		"https://spinsha.re/song/123",
		"https://store.steampowered.com/app/1058830/Spin_Rhythm_XD/",
		"http://example.com:8080/path?q=1#top",
		"https://192.168.1.1/test",
		"https://[::1]:8443/ok",
	}
	for _, u := range valid {
		if _, err := ValidateExternalURL(u); err != nil {
			t.Errorf("expected valid URL %q, got error: %v", u, err)
		}
	}

	invalid := []string{
		"",
		"javascript:alert(1)",
		"data:text/html,hi",
		"file:///C:/Windows/win.ini",
		"https://user:pass@spinsha.re/",
		"https://spinsha.re\\evil",
		"https://spinsha.re/foo bar",
		"https://spinsha.re/foo\nbar",
		"https://127.1/",
		"https://0177.0.0.1/",
		"https://0x7f000001/",
		"https://[fe80::1%25eth0]/",
		"https://spinsha.re:99999/",
		"https://spinsha.re:/",
		"https://-bad.example.com/",
		"https://bad-.example.com/",
	}
	for _, u := range invalid {
		if _, err := ValidateExternalURL(u); err == nil {
			t.Errorf("expected invalid URL %q to be rejected", u)
		}
	}
}

func TestMaintenanceGateAndDPAPI(t *testing.T) {
	gate1, err := MaintenanceGateName(`C:\Users\Test\AppData\Local\SpinShareBrowser`)
	if err != nil {
		t.Fatalf("MaintenanceGateName failed: %v", err)
	}
	gate2, err := MaintenanceGateName(`c:\users\test\appdata\local\spinsharebrowser`)
	if err != nil {
		t.Fatalf("MaintenanceGateName lower failed: %v", err)
	}
	if gate1 != gate2 {
		t.Fatalf("expected case-folded gate names to match: %q vs %q", gate1, gate2)
	}
	if !strings.HasPrefix(gate1, `Local\SpinShareBrowserMaintenance-`) || len(gate1) != len(`Local\SpinShareBrowserMaintenance-`)+64 {
		t.Fatalf("unexpected gate format: %q", gate1)
	}

	entropy := []byte("SpinShareBrowser-session-v1")
	secret := []byte(`{"schemaVersion":1,"cookies":[{"name":"PHPSESSID","value":"abc"}]}`)
	enc, err := DPAPIProtect(secret, entropy)
	if err != nil {
		t.Fatalf("DPAPIProtect failed: %v", err)
	}
	if bytes.Equal(enc, secret) {
		t.Fatal("DPAPIProtect output matched plaintext")
	}
	dec, err := DPAPIUnprotect(enc, entropy)
	if err != nil {
		t.Fatalf("DPAPIUnprotect failed: %v", err)
	}
	if !bytes.Equal(dec, secret) {
		t.Fatalf("DPAPIUnprotect mismatch: got %q", dec)
	}
	if _, err := DPAPIUnprotect(enc, []byte("wrong-entropy")); err == nil {
		t.Fatal("expected wrong entropy to fail DPAPIUnprotect")
	}
}

func TestNamedMutex(t *testing.T) {
	name := `Local\SpinShareBrowserTestMutex-9f7c1e`
	m1, ok, err := TryAcquireMutex(name)
	if err != nil || !ok {
		t.Fatalf("first acquire failed: ok=%v err=%v", ok, err)
	}
	defer m1.Release()

	// Note: Windows mutexes are re-entrant within the same thread; releasing and re-acquiring works cleanly.
	m1.Release()
	m2, ok, err := TryAcquireMutex(name)
	if err != nil || !ok {
		t.Fatalf("re-acquire after release failed: ok=%v err=%v", ok, err)
	}
	m2.Release()
}
