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
	dpapiEntropy = []byte("SpinShareBrowser-session-v1")

	ErrNotConnected   = errors.New("not_connected")
	ErrSessionExpired = errors.New("session_expired")
	ErrInvalidSession = errors.New("invalid_session")
)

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
	Connected   bool   `json:"connected"`
	UserID      int64  `json:"userId"`
	Username    string `json:"username"`
	LoginActive bool   `json:"loginActive"`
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

// hasLiveSession verifies whether the validated cookies can still represent a live sign-in.
// If Symfony's persistent REMEMBERME cookie is present and expired (with no other live
// persistent auth cookie), or if all stored cookies are already expired, the saved session
// is stale and must not be reported as connected.
func hasLiveSession(d Data, nowUnix int64) bool {
	hasLiveAny := false
	hasLivePersistent := false
	hasExpiredRememberMe := false
	for _, c := range d.Cookies {
		isRemember := strings.EqualFold(c.Name, "REMEMBERME")
		if c.Expires == nil {
			hasLiveAny = true
			continue
		}
		if *c.Expires > nowUnix {
			hasLiveAny = true
			hasLivePersistent = true
		} else if isRemember {
			hasExpiredRememberMe = true
		}
	}
	if !hasLiveAny {
		return false
	}
	if hasExpiredRememberMe && !hasLivePersistent {
		return false
	}
	return true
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

// Store manages the DPAPI-encrypted session.dat, live Set-Cookie rotation, and the
// SpinShareWeb HTTP client.
type Store struct {
	stateDir    string
	tempDir     string
	origin      string
	httpClient  *http.Client
	writeQueue  *WriteQueue

	mu          sync.RWMutex
	data        *Data
	loginActive bool
	onChange    func(Status)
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
	_ = s.Load()
	return s
}

// Origin returns the configured SpinShare site origin (default https://spinsha.re).
func (s *Store) Origin() string { return s.origin }

// WriteQueue returns the serial write queue shared across upstream write operations.
func (s *Store) WriteQueue() *WriteQueue { return s.writeQueue }

// Load reads and DPAPI-decrypts stateDir/session.dat into memory.
func (s *Store) Load() error {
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
		s.data = nil
		s.mu.Unlock()
		return ErrSessionExpired
	}
	s.mu.Lock()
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
	if err := fsguard.AtomicWriteFile(filepath.Join(s.stateDir, SessionFileName), enc, s.tempDir); err != nil {
		return err
	}
	s.mu.Lock()
	s.data = &valid
	st := s.statusLocked()
	cb := s.onChange
	s.mu.Unlock()
	if cb != nil {
		cb(st)
	}
	return nil
}

// Clear removes session.dat from disk and clears in-memory credentials.
func (s *Store) Clear() error {
	path := filepath.Join(s.stateDir, SessionFileName)
	err := os.Remove(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.mu.Lock()
	s.data = nil
	st := s.statusLocked()
	cb := s.onChange
	s.mu.Unlock()
	if cb != nil {
		cb(st)
	}
	return nil
}

// Expire clears an upstream-rejected session both in memory and on disk,
// notifying listeners once when transitioning from connected to signed out.
func (s *Store) Expire() {
	path := filepath.Join(s.stateDir, SessionFileName)
	_ = os.Remove(path)
	s.mu.Lock()
	wasConnected := s.data != nil
	s.data = nil
	st := s.statusLocked()
	cb := s.onChange
	s.mu.Unlock()
	if wasConnected && cb != nil {
		cb(st)
	}
}

// SetLoginActive toggles the login-window-open indicator and notifies listeners.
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

// Status returns the current session connection state.
func (s *Store) Status() Status {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.statusLocked()
}

func (s *Store) statusLocked() Status {
	if s.data == nil {
		return Status{Connected: false, LoginActive: s.loginActive}
	}
	return Status{
		Connected:   true,
		UserID:      s.data.Identity.UserID,
		Username:    s.data.Identity.Username,
		LoginActive: s.loginActive,
	}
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
// page ceiling, and detects session expiry automatically.
func (s *Store) DoRequest(ctx context.Context, method, pathOrURL, contentType string, body io.Reader, timeout time.Duration) (statusCode int, finalURL *url.URL, respBody []byte, err error) {
	s.mu.RLock()
	if s.data == nil {
		s.mu.RUnlock()
		return 0, nil, nil, ErrNotConnected
	}
	snapshot := cloneData(*s.data)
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
		if len(via) > 0 && via[len(via)-1].Response != nil {
			rotated = append(rotated, via[len(via)-1].Response.Cookies()...)
		}
		if !strings.EqualFold(req.URL.Host, originURL.Host) {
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

	if LooksLikeLoginPage(resp.Request.URL, raw) {
		s.Expire()
		return resp.StatusCode, resp.Request.URL, raw, ErrSessionExpired
	}

	rotated = append(rotated, resp.Cookies()...)
	if len(rotated) > 0 {
		s.mergeRotatedCookies(rotated)
	}
	return resp.StatusCode, resp.Request.URL, raw, nil
}

func (s *Store) mergeRotatedCookies(incoming []*http.Cookie) {
	s.mu.RLock()
	if s.data == nil {
		s.mu.RUnlock()
		return
	}
	current := cloneData(*s.data)
	s.mu.RUnlock()

	merged := mergeCookies(current.Cookies, incoming)
	if cookiesEqual(current.Cookies, merged) {
		return
	}
	current.Cookies = merged
	// Atomically persist rotated cookies back to DPAPI session.dat.
	_ = s.Save(current)
}

func mergeCookies(existing []Cookie, incoming []*http.Cookie) []Cookie {
	out := append([]Cookie(nil), existing...)
	nowUnix := time.Now().Unix()
	for _, ic := range incoming {
		if ic == nil || strings.TrimSpace(ic.Name) == "" || IsAnalyticsCookie(ic.Name) {
			continue
		}
		dom := ic.Domain
		if dom == "" {
			dom = "spinsha.re"
		}
		if !IsSpinShareDomain(dom) {
			continue
		}
		p := ic.Path
		if p == "" {
			p = "/"
		}
		deleted := ic.MaxAge < 0 || (!ic.Expires.IsZero() && ic.Expires.Unix() <= nowUnix)
		var expPtr *int64
		if !ic.Expires.IsZero() && ic.Expires.Unix() > legacySessionCookieSentinel {
			u := ic.Expires.Unix()
			expPtr = &u
		} else if ic.MaxAge > 0 {
			u := nowUnix + int64(ic.MaxAge)
			expPtr = &u
		}

		matched := false
		for i := 0; i < len(out); i++ {
			if out[i].Name == ic.Name && strings.EqualFold(out[i].Domain, dom) && out[i].Path == p {
				if deleted {
					out = append(out[:i], out[i+1:]...)
				} else {
					out[i].Value = ic.Value
					out[i].Expires = expPtr
					out[i].Secure = ic.Secure
				}
				matched = true
				break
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

// LooksLikeLoginPage detects SpinShare Symfony login redirects, embedded login forms,
// or public SpinShare pages rendered with the anonymous <aside> navigation bar.
func LooksLikeLoginPage(finalURL *url.URL, body []byte) bool {
	if finalURL != nil && strings.HasPrefix(strings.ToLower(finalURL.Path), "/login") {
		return true
	}
	limit := len(body)
	if limit > 65536 {
		limit = 65536
	}
	head := body[:limit]
	if bytes.Contains(head, []byte(`name="_username"`)) {
		return true
	}
	return asideShowsAnonymousLogin(head)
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
