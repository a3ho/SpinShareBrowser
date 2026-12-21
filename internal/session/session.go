package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/winutil"
	"golang.org/x/net/html"
)

const (
	SessionFileName  = "session.dat"
	MaxSessionBytes  = 512 * 1024
	MaxPageBytes     = 4 * 1024 * 1024
	DefaultOrigin    = "https://spinsha.re"
	WriteMinGap      = 1200 * time.Millisecond
	DefaultWriteWait = 300 * time.Second

	// Legacy pywebview/WebView2 exports session cookies without an expiry date as
	// 2001-01-01T00:00:00Z (978307200) or earlier; treat <= this sentinel as nil.
	legacySessionCookieSentinel int64 = 978307200
)

var (
	dpapiEntropy      = []byte("SpinShareBrowser-session-v1")
	dpapiCredsEntropy = []byte("SpinShareBrowser-creds-v1")

	ErrNotConnected       = errors.New("not_connected")
	ErrSessionExpired     = errors.New("session_expired")
	ErrInvalidSession     = errors.New("invalid_session")
	ErrInvalidCredentials = errors.New("invalid_credentials")
	ErrAccountDisabled    = errors.New("account_disabled")
	ErrWebLoginRequired   = errors.New("web_login_required")
	ErrLoginCancelled     = errors.New("login_cancelled")
	ErrLoginInProgress    = errors.New("login_in_progress")
)

// HTTPStatusError reports an explicit non-2xx HTTP status from SpinShare web endpoints
// (e.g., 403 Forbidden, 429 Too Many Requests, 5xx) instead of silently treating it as success.
type HTTPStatusError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *HTTPStatusError) Error() string {
	if e.Code != "" && e.Message != "" {
		return e.Code + ": " + e.Message
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

// Identity stores the authenticated SpinShare user metadata.
type Identity struct {
	UserID      int64  `json:"userId"`
	Username    string `json:"username"`
	UserAgent   string `json:"userAgent"`
	ConnectedAt string `json:"connectedAt"`
}

// Cookie represents one persisted spinsha.re session cookie.
type Cookie struct {
	Name    string  `json:"name"`
	Value   string  `json:"value"`
	Domain  string  `json:"domain"`
	Path    string  `json:"path"`
	Expires *int64  `json:"expires"`
	Secure  bool    `json:"secure"`
}

// Data is the encrypted-at-rest DPAPI payload in session.dat.
type Data struct {
	SchemaVersion int      `json:"schemaVersion"`
	Identity      Identity `json:"identity"`
	Cookies       []Cookie `json:"cookies"`
}

// Status reports the public session status to the UI.
type Status struct {
	Connected        bool   `json:"connected"`
	UserID           int64  `json:"userId"`
	Username         string `json:"username"`
	LoginActive      bool   `json:"loginActive"`
	WebLoginActive   bool   `json:"webLoginActive"`
	AutoRenewEnabled bool   `json:"autoRenewEnabled"`
	AutoRenewing     bool   `json:"autoRenewing"`
	SavedUsername    string `json:"savedUsername,omitempty"`
	NeedsReauth      bool   `json:"needsReauth,omitempty"`
}

// IsSpinShareDomain performs STRICT cookie domain matching:
// exact "spinsha.re" or subdomain ending with ".spinsha.re" (never substring match!).
func IsSpinShareDomain(domain string) bool {
	d := strings.ToLower(strings.TrimSpace(domain))
	d = strings.TrimPrefix(d, ".")
	return d == "spinsha.re" || strings.HasSuffix(d, ".spinsha.re")
}

// IsAnalyticsCookie reports whether a cookie name belongs to non-auth web analytics
// trackers (such as Google Analytics) that must never be treated as an auth credential.
func IsAnalyticsCookie(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "_ga" || lower == "_gid" || lower == "_gat" {
		return true
	}
	return strings.HasPrefix(lower, "_ga_") || strings.HasPrefix(lower, "_gat_")
}

// ValidateData validates decrypted session.dat schema and filters cookies strictly.
func ValidateData(d Data) (Data, error) {
	if d.SchemaVersion != 1 {
		return Data{}, fmt.Errorf("%w: unsupported schemaVersion %d", ErrInvalidSession, d.SchemaVersion)
	}
	if d.Identity.UserID <= 0 || len(d.Identity.Username) == 0 || len(d.Identity.Username) > 64 || strings.TrimSpace(d.Identity.UserAgent) == "" {
		return Data{}, fmt.Errorf("%w: invalid identity", ErrInvalidSession)
	}
	validCookies := make([]Cookie, 0, len(d.Cookies))
	for _, c := range d.Cookies {
		if strings.TrimSpace(c.Name) == "" || !IsSpinShareDomain(c.Domain) || IsAnalyticsCookie(c.Name) {
			continue
		}
		if c.Path == "" {
			c.Path = "/"
		}
		if c.Expires != nil && *c.Expires <= legacySessionCookieSentinel {
			c.Expires = nil
		}
		validCookies = append(validCookies, c)
	}
	if len(validCookies) == 0 {
		return Data{}, fmt.Errorf("%w: no valid spinsha.re cookies", ErrInvalidSession)
	}
	d.Cookies = validCookies
	return d, nil
}

func normalizeCookieDomain(domain string) string {
	d := strings.ToLower(strings.TrimSpace(domain))
	d = strings.TrimPrefix(d, ".")
	if d == "" {
		return "spinsha.re"
	}
	return d
}

func isAuthCookie(name string) bool {
	return strings.EqualFold(name, "REMEMBERME") || strings.EqualFold(name, "PHPSESSID")
}

// hasLiveSession verifies whether the validated auth cookies (REMEMBERME / PHPSESSID)
// can still represent a live sign-in. Non-auth cookies (such as Cloudflare/UI cookies)
// are ignored so they never falsely keep an expired session reported as connected.
func hasLiveSession(d Data, nowUnix int64) bool {
	hasLiveSessionAuth := false
	hasLiveRememberMe := false
	hasExpiredRememberMe := false
	for _, c := range d.Cookies {
		if !isAuthCookie(c.Name) || strings.TrimSpace(c.Value) == "" {
			continue
		}
		if strings.EqualFold(c.Name, "REMEMBERME") {
			if c.Expires == nil || *c.Expires > nowUnix {
				hasLiveRememberMe = true
			} else {
				hasExpiredRememberMe = true
			}
			continue
		}
		if c.Expires == nil || *c.Expires > nowUnix {
			hasLiveSessionAuth = true
		}
	}
	if hasLiveRememberMe {
		return true
	}
	if hasExpiredRememberMe {
		return false
	}
	return hasLiveSessionAuth
}

// WriteQueue serializes all user-initiated upstream web writes with >= 1.2s monotonic spacing
// and zero automatic retries.
type WriteQueue struct {
	mu      sync.Mutex
	minGap  time.Duration
	lastEnd time.Time
}

// NewWriteQueue creates a serial write queue enforcing minGap between operations.
func NewWriteQueue(minGap time.Duration) *WriteQueue {
	if minGap <= 0 {
		minGap = WriteMinGap
	}
	return &WriteQueue{minGap: minGap}
}

// Do executes fn exclusively after waiting for the required monotonic gap since the previous write.
func (q *WriteQueue) Do(ctx context.Context, fn func(context.Context) error) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	if !q.lastEnd.IsZero() {
		wait := q.minGap - time.Since(q.lastEnd)
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
	}
	err := fn(ctx)
	q.lastEnd = time.Now()
	return err
}

// Store manages the DPAPI-encrypted session.dat, optional DPAPI-encrypted credentials.dat
// for seamless 7-day auto-renewal, live Set-Cookie rotation, and the SpinShareWeb HTTP client.
type Store struct {
	stateDir   string
	tempDir    string
	origin     string
	httpClient *http.Client
	writeQueue *WriteQueue

	// Lock ordering hierarchy (acyclic): renewMu -> persistMu -> mu.
	// Callbacks (onChange) are ALWAYS invoked with zero locks held.
	mu                 sync.RWMutex
	data               *Data
	creds              *SavedCredentials
	loginActive        bool
	webLoginActive     bool
	autoRenewing       bool
	needsReauth        bool
	lastReauthUsername string
	renewEpoch         uint64
	sessionEpoch       uint64
	renewCancel        context.CancelFunc
	onChange           func(Status)

	loginMu     sync.Mutex
	loginCancel context.CancelFunc
	renewMu     sync.Mutex
	persistMu   sync.Mutex
}

// StoreOptions configures optional test overrides.
type StoreOptions struct {
	Origin     string
	HTTPClient *http.Client
	WriteGap   time.Duration
	OnChange   func(Status)
}

// NewStore initializes a Session store rooted at stateDir and loads session.dat if present.
func NewStore(stateDir, tempDir string, opts StoreOptions) *Store {
	origin := opts.Origin
	if origin == "" {
		origin = DefaultOrigin
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{
			Timeout:   60 * time.Second,
			Transport: winutil.NewHTTPTransport(nil),
		}
	}
	s := &Store{
		stateDir:   stateDir,
		tempDir:    tempDir,
		origin:     strings.TrimRight(origin, "/"),
		httpClient: hc,
		writeQueue: NewWriteQueue(opts.WriteGap),
		onChange:   opts.OnChange,
	}
	_ = s.loadCredentials()
	_ = s.Load()
	return s
}

// Origin returns the configured SpinShare site origin (default https://spinsha.re).
func (s *Store) Origin() string { return s.origin }

// WriteQueue returns the serial write queue shared across upstream write operations.
func (s *Store) WriteQueue() *WriteQueue { return s.writeQueue }

func (s *Store) bumpEpochAndCancelRenewLocked() uint64 {
	s.sessionEpoch++
	if s.renewCancel != nil {
		s.renewCancel()
		s.renewCancel = nil
	}
	return s.sessionEpoch
}

// Load reads and DPAPI-decrypts stateDir/session.dat into memory.
// When switching to a different session (or clearing an expired session), bumps sessionEpoch
// and cancels any in-flight auto-renewal.
func (s *Store) Load() error {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()

	path := filepath.Join(s.stateDir, SessionFileName)
	enc, err := fsguard.ReadSafeRegularFile(path, MaxSessionBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	plain, err := winutil.DPAPIUnprotect(enc, dpapiEntropy)
	if err != nil {
		return err
	}
	var parsed Data
	if err := json.Unmarshal(plain, &parsed); err != nil {
		return err
	}
	valid, err := ValidateData(parsed)
	if err != nil {
		return err
	}
	if !hasLiveSession(valid, time.Now().Unix()) {
		s.mu.Lock()
		if s.data != nil {
			s.bumpEpochAndCancelRenewLocked()
		}
		s.data = nil
		s.mu.Unlock()
		return ErrSessionExpired
	}
	s.mu.Lock()
	switched := s.data == nil || s.data.Identity.UserID != valid.Identity.UserID || !cookiesEqual(s.data.Cookies, valid.Cookies)
	if switched {
		s.bumpEpochAndCancelRenewLocked()
	}
	s.data = &valid
	s.mu.Unlock()
	return nil
}

// Save encrypts data via DPAPI and atomically persists session.dat.
func (s *Store) Save(d Data) error {
	valid, err := ValidateData(d)
	if err != nil {
		return err
	}
	plain, err := fsguard.MarshalCompactJSON(valid)
	if err != nil {
		return err
	}
	enc, err := winutil.DPAPIProtect(plain, dpapiEntropy)
	if err != nil {
		return err
	}
	s.persistMu.Lock()
	if err := fsguard.AtomicWriteFile(filepath.Join(s.stateDir, SessionFileName), enc, s.tempDir); err != nil {
		s.persistMu.Unlock()
		return err
	}
	s.mu.Lock()
	if s.data == nil || s.data.Identity.UserID != valid.Identity.UserID {
		s.bumpEpochAndCancelRenewLocked()
	}
	s.data = &valid
	st := s.statusLocked()
	cb := s.onChange
	s.mu.Unlock()
	s.persistMu.Unlock()
	if cb != nil {
		cb(st)
	}
	return nil
}

// Clear removes session.dat and any saved auto-renew credentials from disk and memory,
// bumping sessionEpoch and cancelling any in-flight auto-renewal so logout can never resurrect.
func (s *Store) Clear() error {
	s.persistMu.Lock()
	s.mu.Lock()
	s.bumpEpochAndCancelRenewLocked()
	s.data = nil
	s.creds = nil
	s.needsReauth = false
	s.lastReauthUsername = ""
	s.mu.Unlock()

	path := filepath.Join(s.stateDir, SessionFileName)
	err := os.Remove(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		s.persistMu.Unlock()
		return err
	}
	_ = os.Remove(filepath.Join(s.stateDir, CredentialsFileName))

	s.mu.RLock()
	st := s.statusLocked()
	cb := s.onChange
	s.mu.RUnlock()
	s.persistMu.Unlock()
	if cb != nil {
		cb(st)
	}
	return nil
}

// Expire clears an upstream-rejected session both in memory and on disk,
// bumping sessionEpoch, cancelling in-flight renewals, and notifying listeners once.
func (s *Store) Expire() {
	s.persistMu.Lock()
	s.mu.Lock()
	s.bumpEpochAndCancelRenewLocked()
	wasConnected := s.data != nil
	s.data = nil
	st := s.statusLocked()
	cb := s.onChange
	s.mu.Unlock()

	_ = os.Remove(filepath.Join(s.stateDir, SessionFileName))
	s.persistMu.Unlock()

	if wasConnected && cb != nil {
		cb(st)
	}
}

func (s *Store) expireIfEpoch(expectedEpoch uint64) {
	s.persistMu.Lock()
	s.mu.Lock()
	if s.sessionEpoch != expectedEpoch {
		s.mu.Unlock()
		s.persistMu.Unlock()
		return
	}
	s.bumpEpochAndCancelRenewLocked()
	wasConnected := s.data != nil
	s.data = nil
	st := s.statusLocked()
	cb := s.onChange
	s.mu.Unlock()

	_ = os.Remove(filepath.Join(s.stateDir, SessionFileName))
	s.persistMu.Unlock()

	if wasConnected && cb != nil {
		cb(st)
	}
}

// ClearCredentialsForWebLogin clears previously saved direct-login credentials (credentials.dat
// and in-memory creds) after fallback web login succeeds, bumping sessionEpoch and cancelling
// any in-flight auto-renewal so stale credentials cannot overwrite or wipe the new web session.
func (s *Store) ClearCredentialsForWebLogin() error {
	s.persistMu.Lock()
	s.mu.Lock()
	s.bumpEpochAndCancelRenewLocked()
	hadCreds := s.creds != nil
	hadReauth := s.needsReauth || s.lastReauthUsername != ""
	s.creds = nil
	s.needsReauth = false
	s.lastReauthUsername = ""
	s.mu.Unlock()

	err := os.Remove(filepath.Join(s.stateDir, CredentialsFileName))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		s.persistMu.Unlock()
		return err
	}

	s.mu.RLock()
	st := s.statusLocked()
	cb := s.onChange
	s.mu.RUnlock()
	s.persistMu.Unlock()
	if (hadCreds || hadReauth) && cb != nil {
		cb(st)
	}
	return nil
}

// SetLoginActive toggles the login-in-progress indicator and notifies listeners.
func (s *Store) SetLoginActive(active bool) {
	s.mu.Lock()
	s.loginActive = active
	st := s.statusLocked()
	cb := s.onChange
	s.mu.Unlock()
	if cb != nil {
		cb(st)
	}
}

// SetWebLoginActive toggles the fallback web login window indicator and notifies listeners.
func (s *Store) SetWebLoginActive(active bool) {
	s.mu.Lock()
	s.webLoginActive = active
	if active {
		s.loginActive = true
	} else {
		s.loginActive = false
	}
	st := s.statusLocked()
	cb := s.onChange
	s.mu.Unlock()
	if cb != nil {
		cb(st)
	}
}

// Status returns the current session connection state.
func (s *Store) Status() Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.statusLocked()
}

func (s *Store) statusLocked() Status {
	st := Status{
		LoginActive:      s.loginActive || s.webLoginActive,
		WebLoginActive:   s.webLoginActive,
		AutoRenewEnabled: s.creds != nil,
		AutoRenewing:     s.autoRenewing,
		NeedsReauth:      s.needsReauth,
	}
	if s.creds != nil {
		st.SavedUsername = s.creds.Username
	} else if s.lastReauthUsername != "" {
		st.SavedUsername = s.lastReauthUsername
	}
	if s.data != nil {
		st.Connected = true
		st.UserID = s.data.Identity.UserID
		st.Username = s.data.Identity.Username
	}
	return st
}

// CurrentIdentity returns the active user identity or ErrNotConnected.
func (s *Store) CurrentIdentity() (Identity, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.data == nil {
		return Identity{}, ErrNotConnected
	}
	return s.data.Identity, nil
}

// DoRequest sends an authenticated request to a path on the SpinShare origin,
// merges any rotated Set-Cookie headers back to DPAPI session.dat, enforces the 4 MiB
// page ceiling, and transparently auto-renews + replays once when saved credentials exist
// (except for CSRF-bearing POST requests, which must not replay stale tokens).
func (s *Store) DoRequest(ctx context.Context, method, pathOrURL, contentType string, body io.Reader, timeout time.Duration) (statusCode int, finalURL *url.URL, respBody []byte, err error) {
	return s.doRequest(ctx, method, pathOrURL, contentType, body, timeout, true)
}

// DoRequestNoAutoRenew sends an authenticated request without attempting silent auto-renew
// replay on ErrSessionExpired (used for POST requests carrying single-session CSRF _token).
func (s *Store) DoRequestNoAutoRenew(ctx context.Context, method, pathOrURL, contentType string, body io.Reader, timeout time.Duration) (statusCode int, finalURL *url.URL, respBody []byte, err error) {
	return s.doRequest(ctx, method, pathOrURL, contentType, body, timeout, false)
}

func bodyContainsCSRFToken(buffered []byte) bool {
	return bytes.Contains(buffered, []byte("form[_token]")) ||
		bytes.Contains(buffered, []byte("form%5B_token%5D")) ||
		bytes.Contains(buffered, []byte("_csrf_token"))
}

func (s *Store) doRequest(ctx context.Context, method, pathOrURL, contentType string, body io.Reader, timeout time.Duration, allowAutoRenew bool) (statusCode int, finalURL *url.URL, respBody []byte, err error) {
	// Buffer small request bodies (<= 1 MiB) so we can replay seamlessly if auto-renew triggers.
	// Large streaming uploads (> 1 MiB, e.g., chart .zip) use the stream directly because their
	// preceding GET /upload already verifies/renews the session.
	var buffered []byte
	replayable := body == nil
	if body != nil {
		switch b := body.(type) {
		case *bytes.Reader:
			if b.Len() <= 1<<20 {
				buffered, _ = io.ReadAll(b)
				replayable = true
			}
		case *bytes.Buffer:
			if b.Len() <= 1<<20 {
				buffered = append([]byte(nil), b.Bytes()...)
				replayable = true
			}
		case *strings.Reader:
			if b.Len() <= 1<<20 {
				buffered, _ = io.ReadAll(b)
				replayable = true
			}
		}
	}
	if method == http.MethodPost && len(buffered) > 0 && bodyContainsCSRFToken(buffered) {
		allowAutoRenew = false
	}

	makeBody := func() io.Reader {
		if replayable {
			if len(buffered) == 0 {
				return nil
			}
			return bytes.NewReader(buffered)
		}
		return body
	}

	s.mu.RLock()
	epochBefore := s.renewEpoch
	sessEpochBefore := s.sessionEpoch
	s.mu.RUnlock()

	code, fURL, raw, reqErr := s.doRequestOnce(ctx, method, pathOrURL, contentType, makeBody(), timeout)
	if errors.Is(reqErr, ErrSessionExpired) && replayable && allowAutoRenew && s.HasSavedCredentials() {
		if s.TryAutoRenew(ctx, true, epochBefore) {
			s.mu.RLock()
			sessEpochAfter := s.sessionEpoch
			s.mu.RUnlock()
			code, fURL, raw, reqErr = s.doRequestOnce(ctx, method, pathOrURL, contentType, makeBody(), timeout)
			if errors.Is(reqErr, ErrSessionExpired) {
				s.expireIfEpoch(sessEpochAfter)
			}
			return code, fURL, raw, reqErr
		}
	}
	if errors.Is(reqErr, ErrSessionExpired) {
		s.expireIfEpoch(sessEpochBefore)
	}
	return code, fURL, raw, reqErr
}

func (s *Store) doRequestOnce(ctx context.Context, method, pathOrURL, contentType string, body io.Reader, timeout time.Duration) (statusCode int, finalURL *url.URL, respBody []byte, err error) {
	s.mu.RLock()
	if s.data == nil {
		s.mu.RUnlock()
		return 0, nil, nil, ErrNotConnected
	}
	snapshot := cloneData(*s.data)
	epochStart := s.sessionEpoch
	s.mu.RUnlock()

	targetURL := pathOrURL
	if strings.HasPrefix(pathOrURL, "/") {
		targetURL = s.origin + pathOrURL
	}
	parsedTarget, err := url.Parse(targetURL)
	if err != nil {
		return 0, nil, nil, err
	}
	originURL, err := url.Parse(s.origin)
	if err != nil {
		return 0, nil, nil, err
	}
	if !strings.EqualFold(parsedTarget.Scheme, originURL.Scheme) || !strings.EqualFold(parsedTarget.Host, originURL.Host) {
		return 0, nil, nil, errors.New("refusing to send session cookies to non-origin host")
	}

	reqCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	// Clone client with redirect policy that strictly stays on origin and tracks Set-Cookie rotation.
	var rotated []*http.Cookie
	client := *s.httpClient
	client.Timeout = 0 // bounded by reqCtx
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		if req.Response != nil {
			rotated = append(rotated, req.Response.Cookies()...)
		}
		if !strings.EqualFold(req.URL.Scheme, originURL.Scheme) || !strings.EqualFold(req.URL.Host, originURL.Host) {
			return http.ErrUseLastResponse
		}
		req.Header.Set("User-Agent", snapshot.Identity.UserAgent)
		req.Header.Set("Cookie", buildCookieHeader(mergeCookies(snapshot.Cookies, rotated), req.URL))
		return nil
	}

	req, err := http.NewRequestWithContext(reqCtx, method, parsedTarget.String(), body)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("User-Agent", snapshot.Identity.UserAgent)
	req.Header.Set("Cookie", buildCookieHeader(snapshot.Cookies, parsedTarget))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxPageBytes+1))
	if err != nil {
		return resp.StatusCode, resp.Request.URL, nil, err
	}
	if len(raw) > MaxPageBytes {
		return resp.StatusCode, resp.Request.URL, nil, errors.New("upstream page exceeds 4 MiB limit")
	}

	if resp.StatusCode == http.StatusUnauthorized || LooksLikeLoginPage(resp.Request.URL, raw) {
		return resp.StatusCode, resp.Request.URL, raw, ErrSessionExpired
	}
	if resp.StatusCode == http.StatusForbidden {
		return resp.StatusCode, resp.Request.URL, raw, &HTTPStatusError{
			StatusCode: resp.StatusCode,
			Code:       "upstream_forbidden",
			Message:    "upstream returned HTTP 403 Forbidden",
		}
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return resp.StatusCode, resp.Request.URL, raw, &HTTPStatusError{
			StatusCode: resp.StatusCode,
			Code:       "upstream_rate_limited",
			Message:    "upstream returned HTTP 429 Too Many Requests",
		}
	}
	if resp.StatusCode >= 500 {
		return resp.StatusCode, resp.Request.URL, raw, &HTTPStatusError{
			StatusCode: resp.StatusCode,
			Code:       "upstream_server_error",
			Message:    fmt.Sprintf("upstream returned HTTP %d", resp.StatusCode),
		}
	}

	rotated = append(rotated, resp.Cookies()...)
	if len(rotated) > 0 {
		s.mergeRotatedCookies(rotated, epochStart)
	}
	return resp.StatusCode, resp.Request.URL, raw, nil
}

func (s *Store) mergeRotatedCookies(incoming []*http.Cookie, epochStart uint64) {
	s.persistMu.Lock()
	s.mu.RLock()
	if s.sessionEpoch != epochStart || s.data == nil {
		s.mu.RUnlock()
		s.persistMu.Unlock()
		return
	}
	current := cloneData(*s.data)
	s.mu.RUnlock()

	merged := mergeCookies(current.Cookies, incoming)
	if cookiesEqual(current.Cookies, merged) {
		s.persistMu.Unlock()
		return
	}
	current.Cookies = merged
	valid, err := ValidateData(current)
	if err != nil {
		s.persistMu.Unlock()
		return
	}
	plain, err := fsguard.MarshalCompactJSON(valid)
	if err != nil {
		s.persistMu.Unlock()
		return
	}
	enc, err := winutil.DPAPIProtect(plain, dpapiEntropy)
	if err != nil {
		s.persistMu.Unlock()
		return
	}
	// Re-verify epoch hasn't changed (guaranteed under persistMu, double-checked defensively).
	s.mu.RLock()
	stillValid := s.sessionEpoch == epochStart && s.data != nil
	s.mu.RUnlock()
	if !stillValid {
		s.persistMu.Unlock()
		return
	}
	if err := fsguard.AtomicWriteFile(filepath.Join(s.stateDir, SessionFileName), enc, s.tempDir); err != nil {
		s.persistMu.Unlock()
		return
	}
	s.mu.Lock()
	if s.sessionEpoch != epochStart {
		s.mu.Unlock()
		s.persistMu.Unlock()
		return
	}
	s.data = &valid
	st := s.statusLocked()
	cb := s.onChange
	s.mu.Unlock()
	s.persistMu.Unlock()
	if cb != nil {
		cb(st)
	}
}

func mergeCookies(existing []Cookie, incoming []*http.Cookie) []Cookie {
	out := append([]Cookie(nil), existing...)
	nowUnix := time.Now().Unix()
	for _, ic := range incoming {
		if ic == nil || strings.TrimSpace(ic.Name) == "" || IsAnalyticsCookie(ic.Name) {
			continue
		}
		dom := normalizeCookieDomain(ic.Domain)
		if !IsSpinShareDomain(dom) {
			continue
		}
		p := ic.Path
		if p == "" {
			p = "/"
		}

		// Per RFC 6265 §5.3: Max-Age takes precedence over Expires.
		var deleted bool
		var expPtr *int64
		switch {
		case ic.MaxAge < 0:
			deleted = true
		case ic.MaxAge > 0:
			u := nowUnix + int64(ic.MaxAge)
			expPtr = &u
		case !ic.Expires.IsZero():
			expUnix := ic.Expires.Unix()
			if expUnix <= nowUnix {
				deleted = true
			} else if expUnix > legacySessionCookieSentinel {
				expPtr = &expUnix
			}
		}

		// Match case-insensitively after stripping leading '.' from domains, removing any duplicates.
		matched := false
		for i := 0; i < len(out); i++ {
			if out[i].Name == ic.Name && normalizeCookieDomain(out[i].Domain) == dom && out[i].Path == p {
				if deleted || matched {
					out = append(out[:i], out[i+1:]...)
					i--
					continue
				}
				out[i].Domain = dom
				out[i].Value = ic.Value
				out[i].Expires = expPtr
				out[i].Secure = ic.Secure
				matched = true
			}
		}
		if !matched && !deleted {
			out = append(out, Cookie{
				Name:    ic.Name,
				Value:   ic.Value,
				Domain:  dom,
				Path:    p,
				Expires: expPtr,
				Secure:  ic.Secure,
			})
		}
	}
	return out
}

func cookiesEqual(a, b []Cookie) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || a[i].Value != b[i].Value || a[i].Domain != b[i].Domain ||
			a[i].Path != b[i].Path || a[i].Secure != b[i].Secure {
			return false
		}
		if (a[i].Expires == nil) != (b[i].Expires == nil) {
			return false
		}
		if a[i].Expires != nil && *a[i].Expires != *b[i].Expires {
			return false
		}
	}
	return true
}

func buildCookieHeader(cookies []Cookie, target *url.URL) string {
	nowUnix := time.Now().Unix()
	isHTTPS := strings.EqualFold(target.Scheme, "https")
	reqPath := target.Path
	if reqPath == "" {
		reqPath = "/"
	}
	var parts []string
	for _, c := range cookies {
		if c.Expires != nil && *c.Expires <= nowUnix {
			continue
		}
		if c.Secure && !isHTTPS && target.Hostname() != "127.0.0.1" && target.Hostname() != "localhost" {
			continue
		}
		if c.Path != "" && c.Path != "/" && !strings.HasPrefix(reqPath, c.Path) {
			continue
		}
		parts = append(parts, c.Name+"="+c.Value)
	}
	return strings.Join(parts, "; ")
}

// LooksLikeLoginPage detects SpinShare Symfony login redirects, real HTML <input name="_username">
// login forms, or public SpinShare pages rendered with the anonymous <aside> navigation bar.
func LooksLikeLoginPage(finalURL *url.URL, body []byte) bool {
	if finalURL != nil && strings.HasPrefix(strings.ToLower(finalURL.Path), "/login") {
		return true
	}
	limit := len(body)
	if limit > 65536 {
		limit = 65536
	}
	head := body[:limit]
	if hasLoginUsernameInput(head) {
		return true
	}
	return asideShowsAnonymousLogin(head)
}

func hasLoginUsernameInput(head []byte) bool {
	if !bytes.Contains(bytes.ToLower(head), []byte("_username")) {
		return false
	}
	doc, err := html.Parse(bytes.NewReader(head))
	if err != nil {
		return false
	}
	found := false
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if found {
			return
		}
		if n.Type == html.ElementNode && n.Data == "input" {
			for _, a := range n.Attr {
				if a.Key == "name" && a.Val == "_username" {
					found = true
					return
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return found
}

// asideShowsAnonymousLogin parses the SpinShare site navigation <aside> block and returns
// true when it renders a /login link without any authenticated /logout or /user/ link.
func asideShowsAnonymousLogin(head []byte) bool {
	lower := bytes.ToLower(head)
	start := bytes.Index(lower, []byte("<aside"))
	if start < 0 {
		return false
	}
	endRel := bytes.Index(lower[start:], []byte("</aside>"))
	if endRel < 0 {
		return false
	}
	snippet := head[start : start+endRel+len("</aside>")]
	doc, err := html.Parse(bytes.NewReader(snippet))
	if err != nil {
		return false
	}
	hasLoginLink := false
	hasSignedInLink := false
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			for _, a := range n.Attr {
				if a.Key == "href" {
					href := strings.ToLower(strings.TrimSpace(a.Val))
					if href == "/login" || strings.HasPrefix(href, "/login?") {
						hasLoginLink = true
					} else if href == "/logout" || strings.HasPrefix(href, "/logout?") || strings.HasPrefix(href, "/user/") {
						hasSignedInLink = true
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return hasLoginLink && !hasSignedInLink
}

// ExtractCSRFToken parses HTML using golang.org/x/net/html and returns the value of
// <input name="form[_token]" value="..."> (or empty string if absent).
func ExtractCSRFToken(rawHTML []byte) string {
	doc, err := html.Parse(bytes.NewReader(rawHTML))
	if err != nil {
		return ""
	}
	var token string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if token != "" {
			return
		}
		if n.Type == html.ElementNode && n.Data == "input" {
			var name, val string
			for _, a := range n.Attr {
				switch a.Key {
				case "name":
					name = a.Val
				case "value":
					val = a.Val
				}
			}
			if name == "form[_token]" && val != "" {
				token = val
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return token
}

// ValidateSessionFile validates an existing DPAPI session.dat file without modifying it
// (used by maintenance cleanup to verify ownership before handle-level deletion).
func ValidateSessionFile(path string) error {
	enc, err := fsguard.ReadSafeRegularFile(path, MaxSessionBytes)
	if err != nil {
		return err
	}
	plain, err := winutil.DPAPIUnprotect(enc, dpapiEntropy)
	if err != nil {
		return err
	}
	var parsed Data
	if err := json.Unmarshal(plain, &parsed); err != nil {
		return err
	}
	_, err = ValidateData(parsed)
	return err
}

func cloneData(d Data) Data {
	out := d
	out.Cookies = make([]Cookie, len(d.Cookies))
	for i, c := range d.Cookies {
		cp := c
		if c.Expires != nil {
			v := *c.Expires
			cp.Expires = &v
		}
		out.Cookies[i] = cp
	}
	return out
}
