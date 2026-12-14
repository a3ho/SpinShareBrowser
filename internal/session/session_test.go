package session

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
)

func TestStrictDomainCheck(t *testing.T) {
	if !IsSpinShareDomain("spinsha.re") || !IsSpinShareDomain(".spinsha.re") || !IsSpinShareDomain("api.spinsha.re") {
		t.Fatal("expected valid spinsha.re domains to pass")
	}
	for _, bad := range []string{"", "evilspinsha.re", "spinsha.re.evil.com", "not-spinsha.re", "example.com"} {
		if IsSpinShareDomain(bad) {
			t.Errorf("expected domain %q to be rejected", bad)
		}
	}
}

func TestDPAPIRoundTripAndSetCookieRotationPersistence(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "State")
	tempDir := filepath.Join(stateDir, "Temp")
	_ = os.MkdirAll(stateDir, 0o700)
	if _, err := fsguard.EnsureOwnerMarker(tempDir, "temp"); err != nil {
		t.Fatal(err)
	}

	var gotCookie string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCookie = r.Header.Get("Cookie")
		http.SetCookie(w, &http.Cookie{
			Name:   "PHPSESSID",
			Value:  "rotated-token-456",
			Domain: "spinsha.re",
			Path:   "/",
		})
		_, _ = w.Write([]byte(`<html><form><input type="hidden" name="form[_token]" value="csrf_xyz"></form></html>`))
	}))
	defer srv.Close()

	store := NewStore(stateDir, tempDir, StoreOptions{Origin: srv.URL, WriteGap: 10 * time.Millisecond})
	err := store.Save(Data{
		SchemaVersion: 1,
		Identity: Identity{
			UserID:      99,
			Username:    "Tester",
			UserAgent:   "SpinShareBrowser/3.0.0",
			ConnectedAt: "2026-12-14T00:00:00Z",
		},
		Cookies: []Cookie{
			{Name: "PHPSESSID", Value: "initial-123", Domain: "spinsha.re", Path: "/"},
			{Name: "EVIL", Value: "dropme", Domain: "evilspinsha.re", Path: "/"},
		},
	})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}

	code, _, body, err := store.DoRequest(context.Background(), http.MethodGet, "/upload", "", nil, 5*time.Second)
	if err != nil || code != 200 {
		t.Fatalf("DoRequest failed: code=%d err=%v", code, err)
	}
	if gotCookie != "PHPSESSID=initial-123" {
		t.Fatalf("expected only spinsha.re cookie sent, got %q", gotCookie)
	}
	if tok := ExtractCSRFToken(body); tok != "csrf_xyz" {
		t.Fatalf("ExtractCSRFToken = %q, want csrf_xyz", tok)
	}

	// Reload from disk in a brand-new Store to confirm rotated Set-Cookie was persisted via DPAPI!
	store2 := NewStore(stateDir, tempDir, StoreOptions{Origin: srv.URL})
	if err := store2.Load(); err != nil {
		t.Fatalf("store2.Load: %v", err)
	}
	if store2.data == nil || len(store2.data.Cookies) != 1 || store2.data.Cookies[0].Value != "rotated-token-456" {
		t.Fatalf("rotated cookie was not persisted to session.dat: %+v", store2.data)
	}
}

func TestWriteQueueSerialSpacing(t *testing.T) {
	q := NewWriteQueue(60 * time.Millisecond)
	start := time.Now()
	if err := q.Do(context.Background(), func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := q.Do(context.Background(), func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 50*time.Millisecond {
		t.Fatalf("expected WriteQueue spacing >= 50ms, got %v", elapsed)
	}
}

func TestAnalyticsFilterLegacySentinelAndExpiredRememberMe(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "State")
	tempDir := filepath.Join(stateDir, "Temp")
	_ = os.MkdirAll(stateDir, 0o700)
	if _, err := fsguard.EnsureOwnerMarker(tempDir, "temp"); err != nil {
		t.Fatal(err)
	}

	future := time.Now().Add(30 * 24 * time.Hour).Unix()
	past := time.Now().Add(-7 * 24 * time.Hour).Unix()
	sentinel := int64(978307200) // 2001-01-01T00:00:00Z from legacy pywebview

	// Analytics-only cookies must never validate as a session.
	if _, err := ValidateData(Data{
		SchemaVersion: 1,
		Identity:      Identity{UserID: 7, Username: "Alice", UserAgent: "UA"},
		Cookies: []Cookie{
			{Name: "_ga", Value: "1", Domain: ".spinsha.re", Path: "/", Expires: &future},
			{Name: "_ga_T0BW6Z5DQC", Value: "2", Domain: ".spinsha.re", Path: "/", Expires: &future},
		},
	}); err == nil {
		t.Fatal("expected analytics-only cookies to be rejected")
	}

	// Legacy 2001-01-01 sentinel must normalize to nil so PHPSESSID is treated as a session cookie.
	validated, err := ValidateData(Data{
		SchemaVersion: 1,
		Identity:      Identity{UserID: 7, Username: "Alice", UserAgent: "UA"},
		Cookies: []Cookie{
			{Name: "_ga", Value: "drop", Domain: ".spinsha.re", Path: "/", Expires: &future},
			{Name: "PHPSESSID", Value: "live-sid", Domain: "spinsha.re", Path: "/", Expires: &sentinel},
		},
	})
	if err != nil {
		t.Fatalf("ValidateData: %v", err)
	}
	if len(validated.Cookies) != 1 || validated.Cookies[0].Name != "PHPSESSID" || validated.Cookies[0].Expires != nil {
		t.Fatalf("unexpected validated cookies: %+v", validated.Cookies)
	}

	// Simulate real migrated session.dat: future _ga + legacy PHPSESSID + expired REMEMBERME.
	store := NewStore(stateDir, tempDir, StoreOptions{})
	if err := store.Save(Data{
		SchemaVersion: 1,
		Identity:      Identity{UserID: 7, Username: "Alice", UserAgent: "UA"},
		Cookies: []Cookie{
			{Name: "_ga", Value: "ga1", Domain: ".spinsha.re", Path: "/", Expires: &future},
			{Name: "_ga_T0BW6Z5DQC", Value: "ga2", Domain: ".spinsha.re", Path: "/", Expires: &future},
			{Name: "PHPSESSID", Value: "old-sid", Domain: "spinsha.re", Path: "/", Expires: &sentinel},
			{Name: "REMEMBERME", Value: "expired-tok", Domain: "spinsha.re", Path: "/", Expires: &past},
		},
	}); err != nil {
		t.Fatalf("Save: %v", err)
	}

	reloaded := NewStore(stateDir, tempDir, StoreOptions{})
	if reloaded.Status().Connected {
		t.Fatal("expected expired REMEMBERME session not to report connected on startup")
	}
	if err := reloaded.Load(); err != ErrSessionExpired {
		t.Fatalf("expected ErrSessionExpired on Load, got %v", err)
	}
}

func TestAnonymousAsideTriggersAutoExpireWithoutPersistingAnonCookies(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "State")
	tempDir := filepath.Join(stateDir, "Temp")
	_ = os.MkdirAll(stateDir, 0o700)
	if _, err := fsguard.EnsureOwnerMarker(tempDir, "temp"); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/signed-in" {
			_, _ = w.Write([]byte(`<html><aside><nav class="items-right"><a href="/user/7">Alice</a><a href="/logout">Out</a></nav></aside></html>`))
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "PHPSESSID", Value: "anon-sid", Domain: "spinsha.re", Path: "/"})
		_, _ = w.Write([]byte(`<html><aside><nav class="items-right"><a class="item" href="/login" title="Login/Register"></a></nav></aside><form><textarea name="reviewComment"></textarea></form></html>`))
	}))
	defer srv.Close()

	var transitions []bool
	store := NewStore(stateDir, tempDir, StoreOptions{
		Origin: srv.URL,
		OnChange: func(st Status) {
			transitions = append(transitions, st.Connected)
		},
	})
	if err := store.Save(Data{
		SchemaVersion: 1,
		Identity:      Identity{UserID: 7, Username: "Alice", UserAgent: "UA"},
		Cookies:       []Cookie{{Name: "PHPSESSID", Value: "sid-1", Domain: "spinsha.re", Path: "/"}},
	}); err != nil {
		t.Fatal(err)
	}

	// Signed-in <aside> must succeed normally.
	if _, _, _, err := store.DoRequest(context.Background(), http.MethodGet, "/signed-in", "", nil, 5*time.Second); err != nil {
		t.Fatalf("expected signed-in page to pass, got %v", err)
	}

	// Public page rendered with anonymous <aside> must return ErrSessionExpired and clear session.dat!
	if _, _, _, err := store.DoRequest(context.Background(), http.MethodGet, "/song/15548?tab=reviews&action=add", "", nil, 5*time.Second); err != ErrSessionExpired {
		t.Fatalf("expected ErrSessionExpired, got %v", err)
	}
	if store.Status().Connected {
		t.Fatal("expected store to transition to disconnected after ErrSessionExpired")
	}
	if _, err := os.Stat(filepath.Join(stateDir, SessionFileName)); !os.IsNotExist(err) {
		t.Fatalf("expected session.dat to be removed on Expire, stat err=%v", err)
	}
	if len(transitions) < 2 || transitions[len(transitions)-1] != false {
		t.Fatalf("expected OnChange false notification, got %v", transitions)
	}
}
