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
