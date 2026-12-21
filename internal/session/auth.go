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
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/version"
	"github.com/a3ho/SpinShareBrowser/internal/winutil"
	"golang.org/x/net/html"
)

const (
	CredentialsFileName = "credentials.dat"
	MaxCredentialsBytes = 16 * 1024
	directLoginTimeout  = 20 * time.Second
	proactiveRenewLead  = 24 * time.Hour // Renew REMEMBERME when <= 24h left of its 7-day lifetime
)

var reUserHref = regexp.MustCompile(`^/user/(\d+)(?:/|$)`)

// SavedCredentials is the optional DPAPI-encrypted auto-renew credential payload.
// It is strictly scoped to the current Windows user account and never sent to the frontend.
type SavedCredentials struct {
	SchemaVersion int    `json:"schemaVersion"`
	Username      string `json:"username"`
	Password      string `json:"password"`
	SavedAt       string `json:"savedAt"`
}

func validateCredentials(c SavedCredentials) (SavedCredentials, error) {
	if c.SchemaVersion != 1 {
		return SavedCredentials{}, fmt.Errorf("%w: unsupported credentials schemaVersion %d", ErrInvalidSession, c.SchemaVersion)
	}
	c.Username = strings.TrimSpace(c.Username)
	if c.Username == "" || len(c.Username) > 128 || c.Password == "" || len(c.Password) > 512 {
		return SavedCredentials{}, fmt.Errorf("%w: invalid credentials payload", ErrInvalidSession)
	}
	return c, nil
}

// ValidateCredentialsFile verifies an existing DPAPI credentials.dat file without modifying it
// (used by maintenance cleanup during uninstall).
func ValidateCredentialsFile(path string) error {
	enc, err := fsguard.ReadSafeRegularFile(path, MaxCredentialsBytes)
	if err != nil {
		return err
	}
	plain, err := winutil.DPAPIUnprotect(enc, dpapiCredsEntropy)
	if err != nil {
		return err
	}
	var parsed SavedCredentials
	if err := json.Unmarshal(plain, &parsed); err != nil {
		return err
	}
	_, err = validateCredentials(parsed)
	return err
}

func (s *Store) loadCredentials() error {
	path := filepath.Join(s.stateDir, CredentialsFileName)
	enc, err := fsguard.ReadSafeRegularFile(path, MaxCredentialsBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	plain, err := winutil.DPAPIUnprotect(enc, dpapiCredsEntropy)
	if err != nil {
		return err
	}
	var parsed SavedCredentials
	if err := json.Unmarshal(plain, &parsed); err != nil {
		return err
	}
	valid, err := validateCredentials(parsed)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.creds = &valid
	s.mu.Unlock()
	return nil
}

func (s *Store) saveCredentials(username, password string) error {
	valid, err := validateCredentials(SavedCredentials{
		SchemaVersion: 1,
		Username:      username,
		Password:      password,
		SavedAt:       time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return err
	}
	plain, err := fsguard.MarshalCompactJSON(valid)
	if err != nil {
		return err
	}
	enc, err := winutil.DPAPIProtect(plain, dpapiCredsEntropy)
	if err != nil {
		return err
	}
	if err := fsguard.AtomicWriteFile(filepath.Join(s.stateDir, CredentialsFileName), enc, s.tempDir); err != nil {
		return err
	}
	s.mu.Lock()
	s.creds = &valid
	s.mu.Unlock()
	return nil
}

func (s *Store) clearCredentialsFile() {
	_ = os.Remove(filepath.Join(s.stateDir, CredentialsFileName))
	s.mu.Lock()
	s.creds = nil
	s.mu.Unlock()
}

// HasSavedCredentials reports whether DPAPI-protected auto-renew credentials exist locally.
func (s *Store) HasSavedCredentials() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.creds != nil
}

// NeedsProactiveRenew reports whether the store has saved auto-renew credentials and either
// lacks a live session or has a REMEMBERME cookie expiring within 24 hours.
func (s *Store) NeedsProactiveRenew(nowUnix int64) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.creds == nil {
		return false
	}
	if s.data == nil {
		return true
	}
	leadSec := int64(proactiveRenewLead / time.Second)
	for _, c := range s.data.Cookies {
		if strings.EqualFold(c.Name, "REMEMBERME") && c.Expires != nil {
			return *c.Expires-nowUnix <= leadSec
		}
	}
	return false
}

// CancelDirectLogin aborts any in-flight native direct login request immediately.
func (s *Store) CancelDirectLogin() {
	s.loginMu.Lock()
	cancel := s.loginCancel
	s.loginMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// LoginWithCredentials authenticates directly against SpinShare's Symfony form login
// (GET /login -> POST /login_check), persists the DPAPI session, and optionally stores
// DPAPI-encrypted credentials for seamless 7-day auto-renewal.
func (s *Store) LoginWithCredentials(ctx context.Context, username, password string, keepSignedIn bool) (Status, error) {
	username = strings.TrimSpace(username)
	if username == "" || password == "" {
		return s.Status(), ErrInvalidCredentials
	}

	s.loginMu.Lock()
	if s.loginCancel != nil {
		s.loginMu.Unlock()
		return s.Status(), ErrLoginInProgress
	}
	reqCtx, cancel := context.WithTimeout(ctx, directLoginTimeout)
	s.loginCancel = cancel
	s.loginMu.Unlock()

	s.SetLoginActive(true)
	defer func() {
		cancel()
		s.loginMu.Lock()
		s.loginCancel = nil
		s.loginMu.Unlock()
		s.mu.Lock()
		stillActive := s.loginActive
		if stillActive {
			s.loginActive = false
		}
		st := s.statusLocked()
		cb := s.onChange
		s.mu.Unlock()
		if stillActive && cb != nil {
			cb(st)
		}
	}()

	data, err := s.performDirectLogin(reqCtx, username, password)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return s.Status(), ErrLoginCancelled
		}
		return s.Status(), err
	}

	valid, err := ValidateData(data)
	if err != nil {
		return s.Status(), err
	}
	plain, err := fsguard.MarshalCompactJSON(valid)
	if err != nil {
		return s.Status(), err
	}
	enc, err := winutil.DPAPIProtect(plain, dpapiEntropy)
	if err != nil {
		return s.Status(), err
	}

	s.persistMu.Lock()
	s.mu.Lock()
	s.bumpEpochAndCancelRenewLocked()
	s.mu.Unlock()

	if keepSignedIn {
		_ = s.saveCredentials(username, password)
	} else {
		s.clearCredentialsFile()
	}

	if err := fsguard.AtomicWriteFile(filepath.Join(s.stateDir, SessionFileName), enc, s.tempDir); err != nil {
		s.persistMu.Unlock()
		return s.Status(), err
	}

	s.mu.Lock()
	s.data = &valid
	s.needsReauth = false
	s.lastReauthUsername = ""
	s.loginActive = false
	s.renewEpoch++
	st := s.statusLocked()
	cb := s.onChange
	s.mu.Unlock()
	s.persistMu.Unlock()

	if cb != nil {
		cb(st)
	}
	return st, nil
}

// TryAutoRenew silently re-authenticates using DPAPI-saved credentials so the user
// stays signed in past SpinShare's hard-coded 7-day REMEMBERME expiration.
// When force is true (upstream rejected an active request), it always renews unless
// another concurrent caller already advanced renewEpoch past observedEpoch.
// Verifies sessionEpoch under persistMu before persisting or wiping disk files so
// concurrent logout or account switch can never resurrect or wipe a newer account.
func (s *Store) TryAutoRenew(ctx context.Context, force bool, observedEpoch uint64) bool {
	s.renewMu.Lock()
	defer s.renewMu.Unlock()

	s.mu.Lock()
	if s.creds == nil {
		s.mu.Unlock()
		return false
	}
	creds := *s.creds
	epochStart := s.sessionEpoch
	// If another caller already completed a renewal after we failed, reuse the fresh session!
	if force && s.renewEpoch > observedEpoch && s.data != nil {
		s.mu.Unlock()
		return true
	}
	if !force && s.data != nil && hasLiveSession(*s.data, time.Now().Unix()) && !s.isExpiringSoonLocked(time.Now().Unix()) {
		s.mu.Unlock()
		return true
	}
	renewCtx, cancel := context.WithTimeout(ctx, directLoginTimeout)
	s.renewCancel = cancel
	s.autoRenewing = true
	stStart := s.statusLocked()
	cb := s.onChange
	s.mu.Unlock()
	if cb != nil {
		cb(stStart)
	}

	defer func() {
		cancel()
		s.mu.Lock()
		if s.sessionEpoch == epochStart {
			s.renewCancel = nil
		}
		s.autoRenewing = false
		stEnd := s.statusLocked()
		cbEnd := s.onChange
		s.mu.Unlock()
		if cbEnd != nil {
			cbEnd(stEnd)
		}
	}()

	data, err := s.performDirectLogin(renewCtx, creds.Username, creds.Password)
	if err != nil {
		if errors.Is(err, ErrInvalidCredentials) || errors.Is(err, ErrAccountDisabled) {
			// Verify sessionEpoch did not advance (e.g. concurrent logout or login as another user)
			// BEFORE touching credentials.dat or session.dat!
			s.persistMu.Lock()
			s.mu.Lock()
			if s.sessionEpoch != epochStart {
				s.mu.Unlock()
				s.persistMu.Unlock()
				return false
			}
			s.sessionEpoch++
			s.renewCancel = nil
			s.creds = nil
			s.data = nil
			s.needsReauth = true
			s.lastReauthUsername = creds.Username
			s.mu.Unlock()

			_ = os.Remove(filepath.Join(s.stateDir, CredentialsFileName))
			_ = os.Remove(filepath.Join(s.stateDir, SessionFileName))
			s.persistMu.Unlock()
		}
		return false
	}

	valid, err := ValidateData(data)
	if err != nil {
		return false
	}
	plain, err := fsguard.MarshalCompactJSON(valid)
	if err != nil {
		return false
	}
	enc, err := winutil.DPAPIProtect(plain, dpapiEntropy)
	if err != nil {
		return false
	}

	s.persistMu.Lock()
	s.mu.RLock()
	if s.sessionEpoch != epochStart {
		s.mu.RUnlock()
		s.persistMu.Unlock()
		return false
	}
	s.mu.RUnlock()

	if err := fsguard.AtomicWriteFile(filepath.Join(s.stateDir, SessionFileName), enc, s.tempDir); err != nil {
		s.persistMu.Unlock()
		return false
	}

	s.mu.Lock()
	if s.sessionEpoch != epochStart {
		s.mu.Unlock()
		s.persistMu.Unlock()
		return false
	}
	s.data = &valid
	s.needsReauth = false
	s.lastReauthUsername = ""
	s.renewEpoch++
	st := s.statusLocked()
	cbSaved := s.onChange
	s.mu.Unlock()
	s.persistMu.Unlock()

	if cbSaved != nil {
		cbSaved(st)
	}
	return true
}

func (s *Store) isExpiringSoonLocked(nowUnix int64) bool {
	if s.data == nil {
		return true
	}
	leadSec := int64(proactiveRenewLead / time.Second)
	for _, c := range s.data.Cookies {
		if strings.EqualFold(c.Name, "REMEMBERME") && c.Expires != nil {
			return *c.Expires-nowUnix <= leadSec
		}
	}
	return false
}

// ClearNeedsReauth resets the password-changed notice after the user re-authenticates via web login.
func (s *Store) ClearNeedsReauth() {
	s.mu.Lock()
	changed := s.needsReauth || s.lastReauthUsername != ""
	s.needsReauth = false
	s.lastReauthUsername = ""
	s.renewEpoch++
	st := s.statusLocked()
	cb := s.onChange
	s.mu.Unlock()
	if changed && cb != nil {
		cb(st)
	}
}

func (s *Store) performDirectLogin(ctx context.Context, username, password string) (Data, error) {
	originURL, err := url.Parse(s.origin)
	if err != nil {
		return Data{}, err
	}
	ua := version.UserAgent()
	var jar []Cookie

	doStep := func(method, path, contentType string, body io.Reader, referer string) (int, *url.URL, []byte, error) {
		targetURL, err := url.Parse(s.origin + path)
		if err != nil {
			return 0, nil, nil, err
		}
		client := *s.httpClient
		client.Timeout = 0 // bounded by ctx
		client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("too many redirects")
			}
			if req.Response != nil {
				jar = mergeCookies(jar, req.Response.Cookies())
			}
			if !strings.EqualFold(req.URL.Scheme, originURL.Scheme) || !strings.EqualFold(req.URL.Host, originURL.Host) {
				return http.ErrUseLastResponse
			}
			req.Header.Set("User-Agent", ua)
			if ch := buildCookieHeader(jar, req.URL); ch != "" {
				req.Header.Set("Cookie", ch)
			}
			return nil
		}

		req, err := http.NewRequestWithContext(ctx, method, targetURL.String(), body)
		if err != nil {
			return 0, nil, nil, err
		}
		req.Header.Set("User-Agent", ua)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if referer != "" {
			req.Header.Set("Referer", referer)
			req.Header.Set("Origin", s.origin)
		}
		if ch := buildCookieHeader(jar, targetURL); ch != "" {
			req.Header.Set("Cookie", ch)
		}

		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, nil, err
		}
		defer resp.Body.Close()

		jar = mergeCookies(jar, resp.Cookies())
		raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxPageBytes+1))
		if err != nil {
			return resp.StatusCode, resp.Request.URL, nil, err
		}
		if len(raw) > MaxPageBytes {
			return resp.StatusCode, resp.Request.URL, nil, errors.New("login page exceeded 4 MiB limit")
		}
		return resp.StatusCode, resp.Request.URL, raw, nil
	}

	// Step 1: GET /login to acquire initial PHPSESSID and Symfony _csrf_token.
	code, finalURL, loginHTML, err := doStep(http.MethodGet, "/login", "", nil, "")
	if err != nil {
		return Data{}, err
	}
	if code == http.StatusTooManyRequests {
		return Data{}, &HTTPStatusError{StatusCode: code, Code: "upstream_rate_limited", Message: "HTTP 429 from /login"}
	}
	if code == http.StatusForbidden {
		if _, hasCap, _ := inspectLoginForm(loginHTML); hasCap {
			return Data{}, ErrWebLoginRequired
		}
		return Data{}, &HTTPStatusError{StatusCode: code, Code: "upstream_forbidden", Message: "HTTP 403 from /login"}
	}
	if code >= 500 {
		return Data{}, &HTTPStatusError{StatusCode: code, Code: "upstream_server_error", Message: fmt.Sprintf("HTTP %d from /login", code)}
	}
	csrf, hasCaptcha, hasForm := inspectLoginForm(loginHTML)
	if hasCaptcha || !hasForm || csrf == "" {
		// Upstream added CAPTCHA / 2FA / external OAuth -> guide user smoothly to fallback web window.
		return Data{}, ErrWebLoginRequired
	}
	_ = finalURL

	// Step 2: POST /login_check with Symfony FOSUserBundle fields.
	form := url.Values{}
	form.Set("_username", username)
	form.Set("_password", password)
	form.Set("_csrf_token", csrf)
	form.Set("_remember_me", "on")
	form.Set("_submit", "Log in")

	postCode, postFinalURL, postHTML, err := doStep(
		http.MethodPost,
		"/login_check",
		"application/x-www-form-urlencoded",
		strings.NewReader(form.Encode()),
		s.origin+"/login",
	)
	if err != nil {
		return Data{}, err
	}
	if postCode == http.StatusTooManyRequests {
		return Data{}, &HTTPStatusError{StatusCode: postCode, Code: "upstream_rate_limited", Message: "HTTP 429 from /login_check"}
	}
	if postCode == http.StatusForbidden {
		if _, hasCap, _ := inspectLoginForm(postHTML); hasCap {
			return Data{}, ErrWebLoginRequired
		}
		return Data{}, &HTTPStatusError{StatusCode: postCode, Code: "upstream_forbidden", Message: "HTTP 403 from /login_check"}
	}
	if postCode >= 500 {
		return Data{}, &HTTPStatusError{StatusCode: postCode, Code: "upstream_server_error", Message: fmt.Sprintf("HTTP %d from /login_check", postCode)}
	}

	// Check if upstream bounced back to /login or challenged with a captcha / 2FA step.
	if LooksLikeLoginPage(postFinalURL, postHTML) {
		return Data{}, classifyLoginBounce(postCode, postFinalURL, postHTML)
	}

	// Step 3: Extract authenticated userId from <aside> profile link (falling back to GET /).
	userID := parseSignedInUserID(postHTML)
	if userID <= 0 {
		_, homeURL, homeHTML, err := doStep(http.MethodGet, "/", "", nil, "")
		if err != nil {
			return Data{}, err
		}
		if LooksLikeLoginPage(homeURL, homeHTML) {
			return Data{}, ErrWebLoginRequired
		}
		userID = parseSignedInUserID(homeHTML)
	}
	if userID <= 0 {
		// Possibly an unfamiliar intermediate page (e.g., future 2FA prompt) -> offer web fallback.
		return Data{}, ErrWebLoginRequired
	}

	// Step 4: Resolve canonical username from public Open API /api/user/{id}.
	canonicalUsername, err := s.fetchCanonicalUsername(ctx, userID, ua, jar)
	if err != nil || canonicalUsername == "" {
		canonicalUsername = username
	}

	validated, err := ValidateData(Data{
		SchemaVersion: 1,
		Identity: Identity{
			UserID:      userID,
			Username:    canonicalUsername,
			UserAgent:   ua,
			ConnectedAt: time.Now().UTC().Format(time.RFC3339),
		},
		Cookies: jar,
	})
	if err != nil {
		return Data{}, err
	}
	return validated, nil
}

func (s *Store) fetchCanonicalUsername(ctx context.Context, userID int64, ua string, cookies []Cookie) (string, error) {
	targetURL, err := url.Parse(fmt.Sprintf("%s/api/user/%d", s.origin, userID))
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "application/json")
	if ch := buildCookieHeader(cookies, targetURL); ch != "" {
		req.Header.Set("Cookie", ch)
	}
	client := *s.httpClient
	client.Timeout = 0
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var env struct {
		Status int `json:"status"`
		Data   struct {
			Username string `json:"username"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&env); err != nil {
		return "", err
	}
	if env.Status != 200 {
		return "", fmt.Errorf("API status %d", env.Status)
	}
	return strings.TrimSpace(env.Data.Username), nil
}

// inspectLoginForm parses /login HTML to extract Symfony's _csrf_token and detect
// whether the standard username/password form is present or a CAPTCHA/challenge appeared.
func inspectLoginForm(rawHTML []byte) (csrfToken string, hasCaptcha bool, hasStandardForm bool) {
	lower := bytes.ToLower(rawHTML)
	if bytes.Contains(lower, []byte("cf-turnstile")) ||
		bytes.Contains(lower, []byte("challenges.cloudflare.com")) ||
		bytes.Contains(lower, []byte("g-recaptcha")) ||
		bytes.Contains(lower, []byte("h-captcha")) {
		hasCaptcha = true
	}

	doc, err := html.Parse(bytes.NewReader(rawHTML))
	if err != nil {
		return "", hasCaptcha, false
	}
	hasUser := false
	hasPass := false
	var walk func(*html.Node)
	walk = func(n *html.Node) {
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
			switch name {
			case "_csrf_token":
				if val != "" && csrfToken == "" {
					csrfToken = val
				}
			case "_username":
				hasUser = true
			case "_password":
				hasPass = true
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return csrfToken, hasCaptcha, hasUser && hasPass
}

// classifyLoginBounce inspects a bounced /login response strictly via HTML error containers
// and form error messages so non-credential failures (429/403/CSRF/captcha) never destroy
// saved credentials and usernames containing words like "banned" never trigger ErrAccountDisabled.
func classifyLoginBounce(statusCode int, finalURL *url.URL, rawHTML []byte) error {
	_, captchaAfter, hasStdForm := inspectLoginForm(rawHTML)
	if captchaAfter {
		return ErrWebLoginRequired
	}
	if statusCode != http.StatusOK {
		return &HTTPStatusError{
			StatusCode: statusCode,
			Code:       "upstream_http_error",
			Message:    fmt.Sprintf("HTTP %d from login check", statusCode),
		}
	}

	errText := extractLoginFormErrorText(rawHTML)
	if errText != "" {
		if strings.Contains(errText, "csrf") {
			return &HTTPStatusError{
				StatusCode: statusCode,
				Code:       "csrf_failed",
				Message:    "login CSRF token was rejected",
			}
		}
		if strings.Contains(errText, "too many") || strings.Contains(errText, "rate limit") || strings.Contains(errText, "try again later") {
			return &HTTPStatusError{
				StatusCode: statusCode,
				Code:       "upstream_rate_limited",
				Message:    "login temporarily rate limited",
			}
		}
		if strings.Contains(errText, "account is disabled") ||
			strings.Contains(errText, "account is locked") ||
			strings.Contains(errText, "account has been suspended") ||
			strings.Contains(errText, "account is banned") ||
			strings.Contains(errText, "account has been banned") ||
			strings.Contains(errText, "you are banned") ||
			strings.Contains(errText, "banned") {
			return ErrAccountDisabled
		}
		if strings.Contains(errText, "invalid credentials") ||
			strings.Contains(errText, "bad credentials") ||
			strings.Contains(errText, "incorrect password") ||
			strings.Contains(errText, "wrong password") ||
			strings.Contains(errText, "invalid username") ||
			strings.Contains(errText, "user not found") ||
			strings.Contains(errText, "could not be found") {
			return ErrInvalidCredentials
		}
		// Unrecognized explicit error container message (e.g. maintenance/verification): do not wipe credentials.
		return &HTTPStatusError{
			StatusCode: statusCode,
			Code:       "login_rejected",
			Message:    "login rejected by upstream",
		}
	}

	if hasStdForm && finalURL != nil && strings.HasPrefix(strings.ToLower(finalURL.Path), "/login") {
		return ErrInvalidCredentials
	}
	return ErrWebLoginRequired
}

func isErrorContainerNode(n *html.Node) bool {
	if n.Type != html.ElementNode {
		return false
	}
	for _, a := range n.Attr {
		switch a.Key {
		case "role":
			if strings.EqualFold(strings.TrimSpace(a.Val), "alert") {
				return true
			}
		case "class":
			for _, cls := range strings.Fields(strings.ToLower(a.Val)) {
				if strings.Contains(cls, "error") ||
					strings.Contains(cls, "alert") ||
					strings.Contains(cls, "danger") ||
					strings.Contains(cls, "flash") ||
					strings.Contains(cls, "invalid-feedback") {
					return true
				}
			}
		}
	}
	return false
}

func collectSafeErrorText(n *html.Node, b *strings.Builder) {
	if n.Type == html.ElementNode {
		switch n.Data {
		case "script", "style", "input", "textarea", "select", "option", "button":
			return
		}
	}
	if n.Type == html.TextNode {
		t := strings.TrimSpace(n.Data)
		if t != "" {
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(t)
		}
		return
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		collectSafeErrorText(c, b)
	}
}

func isLoginFormNode(n *html.Node) bool {
	if n.Type != html.ElementNode || n.Data != "form" {
		return false
	}
	found := false
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if found {
			return
		}
		if cur.Type == html.ElementNode && cur.Data == "input" {
			for _, a := range cur.Attr {
				if a.Key == "name" && a.Val == "_username" {
					found = true
					return
				}
			}
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return found
}

// extractLoginFormErrorText extracts lowercase text strictly from explicit error/alert
// containers or non-label/non-input text nodes inside the login <form>.
func extractLoginFormErrorText(rawHTML []byte) string {
	doc, err := html.Parse(bytes.NewReader(rawHTML))
	if err != nil {
		return ""
	}
	var out strings.Builder
	var walk func(*html.Node, bool)
	walk = func(n *html.Node, inLoginForm bool) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "script", "style", "aside", "nav", "footer", "header":
				return
			}
			if isErrorContainerNode(n) {
				collectSafeErrorText(n, &out)
				return
			}
			if isLoginFormNode(n) {
				inLoginForm = true
			} else if inLoginForm {
				switch n.Data {
				case "input", "label", "button", "a", "select", "option", "textarea", "h1", "h2", "h3":
					return
				}
			}
		} else if n.Type == html.TextNode && inLoginForm {
			t := strings.TrimSpace(n.Data)
			if t != "" {
				if out.Len() > 0 {
					out.WriteByte(' ')
				}
				out.WriteString(t)
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, inLoginForm)
		}
	}
	walk(doc, false)
	return strings.ToLower(strings.TrimSpace(out.String()))
}

// parseSignedInUserID parses the authenticated user ID from <aside> a[href^="/user/{id}"].
func parseSignedInUserID(rawHTML []byte) int64 {
	lower := bytes.ToLower(rawHTML)
	start := bytes.Index(lower, []byte("<aside"))
	if start < 0 {
		return 0
	}
	endRel := bytes.Index(lower[start:], []byte("</aside>"))
	if endRel < 0 {
		return 0
	}
	snippet := rawHTML[start : start+endRel+len("</aside>")]
	doc, err := html.Parse(bytes.NewReader(snippet))
	if err != nil {
		return 0
	}
	var uid int64
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if uid > 0 {
			return
		}
		if n.Type == html.ElementNode && n.Data == "a" {
			for _, a := range n.Attr {
				if a.Key == "href" {
					if m := reUserHref.FindStringSubmatch(strings.TrimSpace(a.Val)); m != nil {
						if v, err := strconv.ParseInt(m[1], 10, 64); err == nil && v > 0 {
							uid = v
							return
						}
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return uid
}
