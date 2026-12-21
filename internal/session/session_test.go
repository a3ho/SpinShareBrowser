package session

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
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

func TestDirectLoginAutoRenewReplayAndPasswordChangeSafety(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "State")
	tempDir := filepath.Join(stateDir, "Temp")
	_ = os.MkdirAll(stateDir, 0o700)
	if _, err := fsguard.EnsureOwnerMarker(tempDir, "temp"); err != nil {
		t.Fatal(err)
	}

	validPassword := "secret-pass-1"
	activeToken := "remember-v1"
	captchaMode := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/login" && r.Method == http.MethodGet:
			if captchaMode {
				_, _ = w.Write([]byte(`<html><div class="cf-turnstile"></div></html>`))
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "PHPSESSID", Value: "pre-login-sid", Domain: "spinsha.re", Path: "/"})
			_, _ = w.Write([]byte(`<html><form action="/login_check" method="post">
				<input type="text" name="_username" />
				<input type="password" name="_password" />
				<input type="hidden" name="_csrf_token" value="csrf-tok-99" />
			</form></html>`))
		case r.URL.Path == "/login_check" && r.Method == http.MethodPost:
			_ = r.ParseForm()
			if r.FormValue("_csrf_token") != "csrf-tok-99" || r.FormValue("_username") != "alice" || r.FormValue("_password") != validPassword {
				http.Redirect(w, r, "/login", http.StatusFound)
				return
			}
			http.SetCookie(w, &http.Cookie{
				Name:    "REMEMBERME",
				Value:   activeToken,
				Domain:  "spinsha.re",
				Path:    "/",
				Expires: time.Now().Add(7 * 24 * time.Hour),
			})
			http.SetCookie(w, &http.Cookie{Name: "PHPSESSID", Value: "auth-sid-" + activeToken, Domain: "spinsha.re", Path: "/"})
			http.Redirect(w, r, "/", http.StatusFound)
		case r.URL.Path == "/" && r.Method == http.MethodGet:
			if c := r.Header.Get("Cookie"); c != "" && containsSubstr(c, "REMEMBERME="+activeToken) {
				_, _ = w.Write([]byte(`<html><aside><nav class="items-right"><a href="/user/42">Alice</a></nav></aside></html>`))
				return
			}
			_, _ = w.Write([]byte(`<html><aside><nav class="items-right"><a href="/login">Login</a></nav></aside></html>`))
		case r.URL.Path == "/api/user/42":
			_, _ = w.Write([]byte(`{"status":200,"data":{"id":42,"username":"AliceOfficial"}}`))
		case r.URL.Path == "/protected" && r.Method == http.MethodPost:
			if containsSubstr(r.Header.Get("Cookie"), "REMEMBERME="+activeToken) {
				_, _ = w.Write([]byte(`<html><aside><nav><a href="/user/42">Alice</a></nav></aside>OK-POST</html>`))
				return
			}
			_, _ = w.Write([]byte(`<html><aside><nav><a href="/login">Login</a></nav></aside></html>`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	store := NewStore(stateDir, tempDir, StoreOptions{Origin: srv.URL})

	// 1. Wrong password returns ErrInvalidCredentials cleanly.
	if _, err := store.LoginWithCredentials(context.Background(), "alice", "wrong", true); err != ErrInvalidCredentials {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}

	// 2. Correct password with keepSignedIn=true persists both session.dat and credentials.dat via DPAPI.
	st, err := store.LoginWithCredentials(context.Background(), "alice", validPassword, true)
	if err != nil || !st.Connected || st.UserID != 42 || st.Username != "AliceOfficial" || !st.AutoRenewEnabled {
		t.Fatalf("LoginWithCredentials unexpected: st=%+v err=%v", st, err)
	}
	if err := ValidateCredentialsFile(filepath.Join(stateDir, CredentialsFileName)); err != nil {
		t.Fatalf("ValidateCredentialsFile failed: %v", err)
	}

	// 3. Upstream rotates/revokes session token -> DoRequest transparently auto-renews AND replays POST!
	activeToken = "remember-v2"
	code, _, body, err := store.DoRequest(context.Background(), http.MethodPost, "/protected", "application/x-www-form-urlencoded", bytes.NewReader([]byte("k=v")), 5*time.Second)
	if err != nil || code != 200 || !containsSubstr(string(body), "OK-POST") {
		t.Fatalf("expected transparent auto-renew + POST replay to succeed, got code=%d err=%v body=%q", code, err, string(body))
	}

	// 4. User changes password on website -> auto-renew fails with ErrInvalidCredentials, wipes credentials.dat, sets NeedsReauth!
	validPassword = "new-website-password"
	activeToken = "remember-v3"
	if _, _, _, err := store.DoRequest(context.Background(), http.MethodPost, "/protected", "", nil, 5*time.Second); err != ErrSessionExpired {
		t.Fatalf("expected ErrSessionExpired after password change, got %v", err)
	}
	stAfter := store.Status()
	if stAfter.Connected || stAfter.AutoRenewEnabled || !stAfter.NeedsReauth || stAfter.SavedUsername != "alice" {
		t.Fatalf("expected NeedsReauth with wiped credentials, got %+v", stAfter)
	}
	if _, err := os.Stat(filepath.Join(stateDir, CredentialsFileName)); !os.IsNotExist(err) {
		t.Fatalf("expected credentials.dat to be wiped on password mismatch, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, SessionFileName)); !os.IsNotExist(err) {
		t.Fatalf("expected session.dat to be wiped on password mismatch, stat err=%v", err)
	}

	// 5. Proactive renew password mismatch also wipes both credentials.dat and session.dat on disk.
	validPassword = "secret-pass-2"
	activeToken = "remember-v4"
	if _, err := store.LoginWithCredentials(context.Background(), "alice", validPassword, true); err != nil {
		t.Fatalf("re-login failed: %v", err)
	}
	validPassword = "changed-again"
	if store.TryAutoRenew(context.Background(), true, store.renewEpoch) {
		t.Fatal("expected proactive renew to fail after password change")
	}
	if _, err := os.Stat(filepath.Join(stateDir, CredentialsFileName)); !os.IsNotExist(err) {
		t.Fatalf("expected proactive renew to wipe credentials.dat, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, SessionFileName)); !os.IsNotExist(err) {
		t.Fatalf("expected proactive renew to wipe session.dat, stat err=%v", err)
	}

	// 6. Captcha introduced on /login -> returns ErrWebLoginRequired for fallback web login.
	captchaMode = true
	if _, err := store.LoginWithCredentials(context.Background(), "alice", validPassword, false); err != ErrWebLoginRequired {
		t.Fatalf("expected ErrWebLoginRequired when captcha appears, got %v", err)
	}
}

func TestRedirectBlocksSchemeDowngrade(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "State")
	tempDir := filepath.Join(stateDir, "Temp")
	_ = os.MkdirAll(stateDir, 0o700)
	if _, err := fsguard.EnsureOwnerMarker(tempDir, "temp"); err != nil {
		t.Fatal(err)
	}

	var downgradeTarget string
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/downgrade" {
			http.Redirect(w, r, downgradeTarget, http.StatusTemporaryRedirect)
			return
		}
		if r.URL.Path == "/login" {
			http.Redirect(w, r, downgradeTarget, http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer tlsSrv.Close()
	// Same host:port but downgraded scheme http:// instead of https://
	downgradeTarget = "http://" + tlsSrv.Listener.Addr().String() + "/leaked"

	store := NewStore(stateDir, tempDir, StoreOptions{
		Origin:     tlsSrv.URL,
		HTTPClient: tlsSrv.Client(),
	})
	if err := store.Save(Data{
		SchemaVersion: 1,
		Identity:      Identity{UserID: 7, Username: "Bob", UserAgent: "SpinShareBrowser/3.0.0", ConnectedAt: "2026-12-15T00:00:00Z"},
		Cookies:       []Cookie{{Name: "PHPSESSID", Value: "secret-sid", Domain: "spinsha.re", Path: "/"}},
	}); err != nil {
		t.Fatal(err)
	}

	code, finalURL, _, err := store.DoRequest(context.Background(), http.MethodGet, "/downgrade", "", nil, 5*time.Second)
	if err != nil {
		t.Fatalf("DoRequest returned unexpected error on blocked downgrade: %v", err)
	}
	if code != http.StatusTemporaryRedirect || finalURL.Scheme != "https" {
		t.Fatalf("expected blocked 307 staying on https, got code=%d url=%v", code, finalURL)
	}

	// Direct login must also refuse scheme downgrade on /login redirect instead of following http://.
	if _, err := store.LoginWithCredentials(context.Background(), "bob", "pw", false); err != ErrWebLoginRequired {
		t.Fatalf("expected ErrWebLoginRequired when /login attempts scheme downgrade, got %v", err)
	}
}

func containsSubstr(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && bytes.Contains([]byte(s), []byte(sub)))
}

// TestLiveSpinShareLoginHandshake verifies against production https://spinsha.re/login
// and POST /login_check that CSRF token extraction, redirect handling, and invalid-credential
// classification match live SpinShare behavior. Gated behind SPINSHARE_LIVE_TEST=1.
func TestLiveSpinShareLoginHandshake(t *testing.T) {
	if os.Getenv("SPINSHARE_LIVE_TEST") != "1" {
		t.Skip("set SPINSHARE_LIVE_TEST=1 to run live SpinShare login handshake test")
	}
	stateDir := filepath.Join(t.TempDir(), "State")
	tempDir := filepath.Join(stateDir, "Temp")
	_ = os.MkdirAll(stateDir, 0o700)
	if _, err := fsguard.EnsureOwnerMarker(tempDir, "temp"); err != nil {
		t.Fatal(err)
	}
	store := NewStore(stateDir, tempDir, StoreOptions{})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := store.LoginWithCredentials(ctx, "spinsharebrowser_nonexistent_probe_user_99999", "invalid-probe-password-12345", false)
	if err != ErrInvalidCredentials {
		t.Fatalf("expected ErrInvalidCredentials from live SpinShare /login_check, got: %v", err)
	}
}

func TestLogoutRacePreventsResurrectionFromAutoRenewAndCookieRotation(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "State")
	tempDir := filepath.Join(stateDir, "Temp")
	_ = os.MkdirAll(stateDir, 0o700)
	_, _ = fsguard.EnsureOwnerMarker(tempDir, "temp")

	renewEntered := make(chan struct{})
	renewRelease := make(chan struct{})
	var blockRenew atomic.Bool
	var rotateEntered = make(chan struct{})
	var rotateRelease = make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/login" && r.Method == http.MethodGet:
			http.SetCookie(w, &http.Cookie{Name: "PHPSESSID", Value: "pre-sid", Domain: "spinsha.re", Path: "/"})
			_, _ = w.Write([]byte(`<html><form action="/login_check" method="post">
				<input name="_username"><input name="_password"><input name="_csrf_token" value="tok1">
			</form></html>`))
		case r.URL.Path == "/login_check" && r.Method == http.MethodPost:
			if blockRenew.Load() {
				select {
				case <-renewEntered:
				default:
					close(renewEntered)
				}
				select {
				case <-renewRelease:
				case <-r.Context().Done():
					return
				}
			}
			http.SetCookie(w, &http.Cookie{Name: "REMEMBERME", Value: "rem-new", Domain: "spinsha.re", Path: "/", MaxAge: 86400})
			http.SetCookie(w, &http.Cookie{Name: "PHPSESSID", Value: "sid-new", Domain: "spinsha.re", Path: "/"})
			http.Redirect(w, r, "/", http.StatusFound)
		case r.URL.Path == "/" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`<html><aside><a href="/user/7">Alice</a></aside></html>`))
		case r.URL.Path == "/api/user/7":
			_, _ = w.Write([]byte(`{"status":200,"data":{"id":7,"username":"Alice"}}`))
		case r.URL.Path == "/slow-rotate":
			close(rotateEntered)
			<-rotateRelease
			http.SetCookie(w, &http.Cookie{Name: "PHPSESSID", Value: "resurrected-sid", Domain: "spinsha.re", Path: "/"})
			_, _ = w.Write([]byte(`<html><aside><a href="/user/7">Alice</a></aside>ok</html>`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	store := NewStore(stateDir, tempDir, StoreOptions{Origin: srv.URL})
	if _, err := store.LoginWithCredentials(context.Background(), "alice", "pass", true); err != nil {
		t.Fatal(err)
	}

	// Case 1: Clear() while TryAutoRenew is in flight must cancel renew and NEVER resurrect session.dat!
	blockRenew.Store(true)
	observedEpoch := store.renewEpoch
	renewDone := make(chan bool, 1)
	go func() {
		renewDone <- store.TryAutoRenew(context.Background(), true, observedEpoch)
	}()
	<-renewEntered
	if err := store.Clear(); err != nil {
		t.Fatal(err)
	}
	close(renewRelease)
	if ok := <-renewDone; ok {
		t.Fatal("TryAutoRenew must return false when Clear() happened mid-flight")
	}
	if store.Status().Connected {
		t.Fatal("session resurrected in memory after Clear()")
	}
	if _, err := os.Stat(filepath.Join(stateDir, SessionFileName)); !os.IsNotExist(err) {
		t.Fatalf("session.dat resurrected on disk after Clear(): err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, CredentialsFileName)); !os.IsNotExist(err) {
		t.Fatalf("credentials.dat still present after Clear(): err=%v", err)
	}

	// Case 2: Clear() while DoRequest is in flight returning Set-Cookie must NOT resurrect session.dat!
	blockRenew.Store(false)
	if _, err := store.LoginWithCredentials(context.Background(), "alice", "pass", true); err != nil {
		t.Fatal(err)
	}
	reqDone := make(chan struct{})
	go func() {
		_, _, _, _ = store.DoRequest(context.Background(), http.MethodGet, "/slow-rotate", "", nil, 5*time.Second)
		close(reqDone)
	}()
	<-rotateEntered
	if err := store.Clear(); err != nil {
		t.Fatal(err)
	}
	close(rotateRelease)
	<-reqDone
	if store.Status().Connected {
		t.Fatal("mergeRotatedCookies resurrected session in memory after Clear()")
	}
	if _, err := os.Stat(filepath.Join(stateDir, SessionFileName)); !os.IsNotExist(err) {
		t.Fatalf("mergeRotatedCookies resurrected session.dat on disk after Clear(): err=%v", err)
	}

	// Case 3: ClearCredentialsForWebLogin clears saved credentials.dat and memory creds.
	if _, err := store.LoginWithCredentials(context.Background(), "alice", "pass", true); err != nil {
		t.Fatal(err)
	}
	if !store.HasSavedCredentials() {
		t.Fatal("expected saved credentials before ClearCredentialsForWebLogin")
	}
	if err := store.ClearCredentialsForWebLogin(); err != nil {
		t.Fatal(err)
	}
	if store.HasSavedCredentials() {
		t.Fatal("expected saved credentials cleared after ClearCredentialsForWebLogin")
	}
	if _, err := os.Stat(filepath.Join(stateDir, CredentialsFileName)); !os.IsNotExist(err) {
		t.Fatalf("expected credentials.dat removed, err=%v", err)
	}
}

func TestCookieMergeRFC6265HasLiveAuthOnlyAndHTTPStatuses(t *testing.T) {
	now := time.Now().Unix()
	future := now + 86400
	past := now - 86400

	// Dot-prefixed domain deduplication + RFC 6265 MaxAge precedence over Expires.
	existing := []Cookie{
		{Name: "PHPSESSID", Value: "old", Domain: ".spinsha.re", Path: "/"},
		{Name: "REMEMBERME", Value: "oldrem", Domain: ".spinsha.re", Path: "/", Expires: &future},
	}
	merged := mergeCookies(existing, []*http.Cookie{
		// MaxAge > 0 MUST win over past Expires!
		{Name: "PHPSESSID", Value: "new", Domain: "spinsha.re", Path: "/", MaxAge: 3600, Expires: time.Unix(past, 0)},
		// MaxAge < 0 MUST delete even with future Expires!
		{Name: "REMEMBERME", Value: "", Domain: "spinsha.re", Path: "/", MaxAge: -1, Expires: time.Unix(future, 0)},
	})
	if len(merged) != 1 || merged[0].Name != "PHPSESSID" || merged[0].Value != "new" || merged[0].Domain != "spinsha.re" {
		t.Fatalf("unexpected RFC6265 merge result: %+v", merged)
	}
	if merged[0].Expires == nil || *merged[0].Expires <= now {
		t.Fatalf("expected MaxAge>0 to set future expiry despite past Expires, got %+v", merged[0].Expires)
	}

	// hasLiveSession must ONLY trust REMEMBERME / PHPSESSID, ignoring cf_clearance / non-auth cookies.
	nonAuthOnly := Data{
		SchemaVersion: 1,
		Identity:      Identity{UserID: 1, Username: "A", UserAgent: "UA"},
		Cookies: []Cookie{
			{Name: "cf_clearance", Value: "cf123", Domain: "spinsha.re", Path: "/", Expires: &future},
			{Name: "REMEMBERME", Value: "dead", Domain: "spinsha.re", Path: "/", Expires: &past},
		},
	}
	if hasLiveSession(nonAuthOnly, now) {
		t.Fatal("hasLiveSession must reject non-auth cf_clearance when REMEMBERME is expired")
	}

	// LooksLikeLoginPage must use HTML DOM <input name="_username">, not substring in text!
	u, _ := url.Parse("https://spinsha.re/song/123")
	if LooksLikeLoginPage(u, []byte(`<html><body><p>Chart note: name="_username" should not match</p></body></html>`)) {
		t.Fatal("LooksLikeLoginPage must not match literal text name=\"_username\" outside <input>")
	}
	if !LooksLikeLoginPage(u, []byte(`<html><body><form><input type="text" name="_username"></form></body></html>`)) {
		t.Fatal("LooksLikeLoginPage must match real <input name=\"_username\">")
	}

	// Banned username in <input value="banned_guy"> with Invalid credentials must NOT trigger ErrAccountDisabled!
	loginURL, _ := url.Parse("https://spinsha.re/login")
	errCred := classifyLoginBounce(200, loginURL, []byte(`<html><form action="/login_check">
		<div class="alert alert-danger">Invalid credentials.</div>
		<input type="text" name="_username" value="banned_player" />
		<input type="password" name="_password" />
	</form></html>`))
	if !errors.Is(errCred, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials for username containing 'banned', got %v", errCred)
	}
	// Explicit banned message in alert container MUST trigger ErrAccountDisabled!
	errBanned := classifyLoginBounce(200, loginURL, []byte(`<html><form action="/login_check">
		<div class="alert alert-danger">Your account has been banned.</div>
		<input type="text" name="_username" value="normal_user" />
		<input type="password" name="_password" />
	</form></html>`))
	if !errors.Is(errBanned, ErrAccountDisabled) {
		t.Fatalf("expected ErrAccountDisabled, got %v", errBanned)
	}
	// CSRF rejection must NOT return ErrInvalidCredentials (so saved credentials.dat survives!).
	errCSRF := classifyLoginBounce(200, loginURL, []byte(`<html><form action="/login_check">
		<div class="alert alert-danger">Invalid CSRF token.</div>
		<input type="text" name="_username" />
		<input type="password" name="_password" />
	</form></html>`))
	if errors.Is(errCSRF, ErrInvalidCredentials) || errors.Is(errCSRF, ErrAccountDisabled) {
		t.Fatalf("CSRF error must not be classified as invalid credentials/disabled: %v", errCSRF)
	}
}

func TestHTTP401403429502AndSecondAttemptExpireAndPreserveCredsOn429(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "State")
	tempDir := filepath.Join(stateDir, "Temp")
	_ = os.MkdirAll(stateDir, 0o700)
	_, _ = fsguard.EnsureOwnerMarker(tempDir, "temp")

	var loginMode atomic.Int32 // 0=ok, 1=429, 2=csrf_fail
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			if loginMode.Load() == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			_, _ = w.Write([]byte(`<html><form action="/login_check" method="post">
				<input name="_username"><input name="_password"><input name="_csrf_token" value="t1">
			</form></html>`))
		case "/login_check":
			if loginMode.Load() == 2 {
				_, _ = w.Write([]byte(`<html><form action="/login_check" method="post">
					<div class="alert">Invalid CSRF token.</div>
					<input name="_username"><input name="_password"><input name="_csrf_token" value="t2">
				</form></html>`))
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "REMEMBERME", Value: "r1", Domain: "spinsha.re", Path: "/", MaxAge: 86400})
			http.Redirect(w, r, "/", http.StatusFound)
		case "/":
			_, _ = w.Write([]byte(`<html><aside><a href="/user/7">Alice</a></aside></html>`))
		case "/api/user/7":
			_, _ = w.Write([]byte(`{"status":200,"data":{"id":7,"username":"Alice"}}`))
		case "/e401":
			w.WriteHeader(http.StatusUnauthorized)
		case "/e403":
			w.WriteHeader(http.StatusForbidden)
		case "/e429":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/e502":
			w.WriteHeader(http.StatusBadGateway)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	store := NewStore(stateDir, tempDir, StoreOptions{Origin: srv.URL})
	if _, err := store.LoginWithCredentials(context.Background(), "alice", "pw", true); err != nil {
		t.Fatal(err)
	}

	// 403 / 429 / 502 must return explicit HTTPStatusError (never silent nil!).
	for _, tc := range []struct {
		path string
		code string
	}{
		{"/e403", "upstream_forbidden"},
		{"/e429", "upstream_rate_limited"},
		{"/e502", "upstream_server_error"},
	} {
		_, _, _, err := store.DoRequest(context.Background(), http.MethodGet, tc.path, "", nil, 5*time.Second)
		var he *HTTPStatusError
		if !errors.As(err, &he) || he.Code != tc.code {
			t.Fatalf("path %s: expected HTTPStatusError(%s), got %v", tc.path, tc.code, err)
		}
	}

	// 429 and CSRF failure during TryAutoRenew MUST NOT wipe credentials.dat!
	loginMode.Store(1)
	if store.TryAutoRenew(context.Background(), true, store.renewEpoch) {
		t.Fatal("expected TryAutoRenew to fail on 429")
	}
	if !store.HasSavedCredentials() {
		t.Fatal("429 on /login must NOT wipe saved credentials.dat")
	}
	loginMode.Store(2)
	if store.TryAutoRenew(context.Background(), true, store.renewEpoch) {
		t.Fatal("expected TryAutoRenew to fail on CSRF error")
	}
	if !store.HasSavedCredentials() {
		t.Fatal("CSRF rejection must NOT wipe saved credentials.dat")
	}

	// HTTP 401 -> auto-renew succeeds -> 2nd attempt STILL returns 401 -> MUST call Expire()!
	loginMode.Store(0)
	if _, _, _, err := store.DoRequest(context.Background(), http.MethodGet, "/e401", "", nil, 5*time.Second); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("expected ErrSessionExpired on persistent 401, got %v", err)
	}
	if store.Status().Connected {
		t.Fatal("expected store to expire after second-attempt ErrSessionExpired")
	}
}
