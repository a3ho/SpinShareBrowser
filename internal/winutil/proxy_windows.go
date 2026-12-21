//go:build windows

package winutil

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/net/proxy"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	modWinHTTP                        = windows.NewLazySystemDLL("winhttp.dll")
	procWinHttpOpen                   = modWinHTTP.NewProc("WinHttpOpen")
	procWinHttpCloseHandle            = modWinHTTP.NewProc("WinHttpCloseHandle")
	procWinHttpGetProxyForUrl         = modWinHTTP.NewProc("WinHttpGetProxyForUrl")
	procWinHttpGetIEProxyConfigForCur = modWinHTTP.NewProc("WinHttpGetIEProxyConfigForCurrentUser")
	procGlobalFree                    = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalFree")
)

const (
	winHTTPFlagAutoProxyAutoDetect = 0x00000001
	winHTTPFlagAutoProxyConfigURL  = 0x00000002
	winHTTPAutoDetectDHCP          = 0x00000001
	winHTTPAutoDetectDNS           = 0x00000002
	winHTTPAccessTypeNamedProxy    = 3
	pacCacheTTL                    = 30 * time.Second
	pacCacheMaxEntries             = 256
)

type winHTTPAutoProxyOptions struct {
	Flags                 uint32
	AutoDetectFlags       uint32
	AutoConfigURL         *uint16
	Reserved              uintptr
	ReservedLen           uint32
	AutoLogonIfChallenged int32
}

type winHTTPProxyInfo struct {
	AccessType  uint32
	Proxy       *uint16
	ProxyBypass *uint16
}

type winHTTPIEProxyConfig struct {
	AutoDetect    int32
	AutoConfigURL *uint16
	Proxy         *uint16
	ProxyBypass   *uint16
}

type pacCacheKey struct {
	pacURL string
	scheme string
	host   string
}

type pacCacheEntry struct {
	proxyURL  *url.URL
	expiresAt time.Time
}

var (
	pacSessionOnce   sync.Once
	pacSessionHandle uintptr

	pacCacheMu sync.Mutex
	pacCache   = map[pacCacheKey]pacCacheEntry{}
)

func getWinHTTPSession() uintptr {
	pacSessionOnce.Do(func() {
		ua, _ := windows.UTF16PtrFromString("SpinShareBrowser")
		hSess, _, _ := procWinHttpOpen.Call(uintptr(unsafe.Pointer(ua)), 1, 0, 0, 0) // WINHTTP_ACCESS_TYPE_NO_PROXY = 1
		pacSessionHandle = hSess
	})
	return pacSessionHandle
}

func cloneURL(u *url.URL) *url.URL {
	if u == nil {
		return nil
	}
	cp := *u
	if u.User != nil {
		ui := *u.User
		cp.User = &ui
	}
	return &cp
}

// isLoopbackHost reports whether host is localhost or a loopback IP literal.
func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.TrimPrefix(strings.TrimSuffix(h, "]"), "[")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

func getEnvProxyVal(names ...string) string {
	for _, n := range names {
		if val := strings.TrimSpace(os.Getenv(n)); val != "" {
			return val
		}
	}
	return ""
}

func parseEnvProxyURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		if u2, err2 := url.Parse("http://" + raw); err2 == nil && u2.Host != "" {
			return u2, nil
		}
	}
	if err != nil {
		return nil, err
	}
	if u.Host == "" {
		return nil, fmt.Errorf("invalid proxy URL %q", raw)
	}
	return u, nil
}

// matchesNoProxy implements standard NO_PROXY / httpproxy matching rules:
// comma-separated entries supporting "*", CIDR ("10.0.0.0/8", "fc00::/7"),
// IP literals with optional port ("1.2.3.4:80", "[::1]:8080"), exact/suffix domains
// ("example.com" matches itself and subdomains; ".example.com" / "*.example.com" match subdomains).
func matchesNoProxy(target *url.URL, noProxy string) bool {
	if target == nil || strings.TrimSpace(noProxy) == "" {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(target.Hostname()))
	if host == "" {
		return false
	}
	port := target.Port()
	if port == "" {
		switch strings.ToLower(target.Scheme) {
		case "http":
			port = "80"
		case "https":
			port = "443"
		case "socks5":
			port = "1080"
		}
	}
	hostIP := net.ParseIP(host)

	for _, rawEntry := range strings.Split(noProxy, ",") {
		p := strings.ToLower(strings.TrimSpace(rawEntry))
		if p == "" {
			continue
		}
		if p == "*" {
			return true
		}
		if _, pnet, err := net.ParseCIDR(p); err == nil {
			if hostIP != nil && pnet.Contains(hostIP) {
				return true
			}
			continue
		}
		phost, pport, err := net.SplitHostPort(p)
		if err == nil {
			if phost == "" {
				continue
			}
			phost = strings.TrimPrefix(strings.TrimSuffix(phost, "]"), "[")
		} else {
			phost = strings.TrimPrefix(strings.TrimSuffix(p, "]"), "[")
			pport = ""
		}
		if pip := net.ParseIP(phost); pip != nil {
			if hostIP != nil && hostIP.Equal(pip) && (pport == "" || pport == port) {
				return true
			}
			continue
		}
		if phost == "" {
			continue
		}
		if strings.HasPrefix(phost, "*.") {
			phost = phost[1:]
		}
		matchSelf := false
		if phost[0] != '.' {
			matchSelf = true
			phost = "." + phost
		}
		if pport != "" && pport != port {
			continue
		}
		if strings.HasSuffix(host, phost) || (matchSelf && host == phost[1:]) {
			return true
		}
	}
	return false
}

// resolveEnvProxy evaluates standard HTTP_PROXY / HTTPS_PROXY / NO_PROXY environment variables
// (lowercase prioritized over uppercase, matching httpproxy.FromEnvironment). When environment
// variables explicitly configure proxy rules and direct this host (e.g. via NO_PROXY), decided is
// true and proxyURL is nil so callers do NOT fall back to Windows registry proxy settings.
func resolveEnvProxy(target *url.URL) (*url.URL, bool) {
	if target == nil {
		return nil, false
	}
	// Lowercase takes priority over uppercase (matching golang.org/x/net/http/httpproxy).
	httpProxy := getEnvProxyVal("http_proxy", "HTTP_PROXY")
	httpsProxy := getEnvProxyVal("https_proxy", "HTTPS_PROXY")
	noProxy := getEnvProxyVal("no_proxy", "NO_PROXY")

	if noProxy != "" && matchesNoProxy(target, noProxy) {
		return nil, true
	}

	scheme := strings.ToLower(strings.TrimSpace(target.Scheme))
	var rawProxy string
	switch scheme {
	case "https":
		rawProxy = httpsProxy
	case "http":
		rawProxy = httpProxy
	}
	if rawProxy == "" {
		return nil, false
	}
	u, err := parseEnvProxyURL(rawProxy)
	if err != nil {
		return nil, false
	}
	return u, true
}

// SystemProxyURL resolves the proxy URL for req using:
//  1. Loopback bypass (127.0.0.1 / ::1 / localhost always direct)
//  2. Standard environment variables (HTTP_PROXY / HTTPS_PROXY / NO_PROXY, honoring explicit direct rules)
//  3. Windows Internet Settings registry (ProxyEnable + ProxyServer + ProxyOverride)
//  4. Windows PAC AutoConfigURL / WPAD auto-detect via WinHttpGetProxyForUrl
func SystemProxyURL(req *http.Request) (*url.URL, error) {
	if req == nil || req.URL == nil {
		return nil, nil
	}
	if isLoopbackHost(req.URL.Hostname()) {
		return nil, nil
	}
	if envProxy, decided := resolveEnvProxy(req.URL); decided {
		return envProxy, nil
	}
	return resolveWindowsSystemProxy(req.URL)
}

func resolveWindowsSystemProxy(target *url.URL) (*url.URL, error) {
	var autoURL string
	var autoDetect bool

	if key, err := registry.OpenKey(
		registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Internet Settings`,
		registry.QUERY_VALUE,
	); err == nil {
		defer key.Close()

		enable, _, _ := key.GetIntegerValue("ProxyEnable")
		if enable == 1 {
			server, _, err := key.GetStringValue("ProxyServer")
			if err == nil && strings.TrimSpace(server) != "" {
				override, _, _ := key.GetStringValue("ProxyOverride")
				if matchesProxyOverride(target.Hostname(), override) {
					return nil, nil
				}
				return parseWindowsProxyServer(server, target.Scheme)
			}
		}

		if v, _, err := key.GetStringValue("AutoConfigURL"); err == nil {
			autoURL = strings.TrimSpace(v)
		}
		if ad, _, err := key.GetIntegerValue("AutoDetect"); err == nil && ad != 0 {
			autoDetect = true
		}
	}

	// Consult WinHttpGetIEProxyConfigForCurrentUser to reliably detect WPAD AutoDetect
	// (stored in DefaultConnectionSettings binary flags) and fallback AutoConfigURL.
	var ieCfg winHTTPIEProxyConfig
	if r, _, _ := procWinHttpGetIEProxyConfigForCur.Call(uintptr(unsafe.Pointer(&ieCfg))); r != 0 {
		defer func() {
			if ieCfg.AutoConfigURL != nil {
				procGlobalFree.Call(uintptr(unsafe.Pointer(ieCfg.AutoConfigURL)))
			}
			if ieCfg.Proxy != nil {
				procGlobalFree.Call(uintptr(unsafe.Pointer(ieCfg.Proxy)))
			}
			if ieCfg.ProxyBypass != nil {
				procGlobalFree.Call(uintptr(unsafe.Pointer(ieCfg.ProxyBypass)))
			}
		}()
		if ieCfg.AutoDetect != 0 {
			autoDetect = true
		}
		if autoURL == "" && ieCfg.AutoConfigURL != nil {
			autoURL = strings.TrimSpace(windows.UTF16PtrToString(ieCfg.AutoConfigURL))
		}
	}

	if autoURL != "" {
		if u, ok := resolvePACProxyWithStatus(target, autoURL); ok {
			return u, nil
		}
	}
	if autoDetect {
		if u, ok := resolvePACProxyWithStatus(target, ""); ok {
			return u, nil
		}
	}
	return nil, nil
}

// parseWindowsProxyServer parses Windows ProxyServer / WinHTTP proxy strings such as:
//   - "127.0.0.1:7897"
//   - "http://127.0.0.1:7897"
//   - "http=127.0.0.1:7890;https=127.0.0.1:7891;socks=127.0.0.1:7892"
//   - "http=127.0.0.1:7890 https=127.0.0.1:7891" (whitespace-separated)
//   - "PROXY 127.0.0.1:8080; DIRECT" / "SOCKS 127.0.0.1:1080" / "SOCKS5 127.0.0.1:1080"
func parseWindowsProxyServer(raw, targetScheme string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	wantScheme := strings.ToLower(strings.TrimSpace(targetScheme))
	if wantScheme == "" {
		wantScheme = "https"
	}

	entries := splitProxyEntries(raw)
	if len(entries) == 0 {
		return nil, nil
	}

	hasSchemeMap := false
	for _, entry := range entries {
		if strings.Contains(entry, "=") && !hasPACDirectivePrefix(entry) {
			hasSchemeMap = true
			break
		}
	}

	var candidate string
	var fallbackSocks string

	if hasSchemeMap {
		for _, part := range entries {
			eq := strings.IndexByte(part, '=')
			if eq <= 0 {
				continue
			}
			k := strings.ToLower(strings.TrimSpace(part[:eq]))
			v := strings.TrimSpace(part[eq+1:])
			if v == "" {
				continue
			}
			if k == wantScheme {
				candidate = v
				break
			}
			if (k == "http" || k == "https") && candidate == "" {
				candidate = v
			}
			if (k == "socks" || k == "socks5" || k == "socks4") && fallbackSocks == "" {
				fallbackSocks = v
			}
		}
		if candidate == "" && fallbackSocks != "" {
			if !strings.Contains(fallbackSocks, "://") {
				fallbackSocks = "socks5://" + fallbackSocks
			}
			candidate = fallbackSocks
		}
	} else {
		for _, entry := range entries {
			fields := strings.Fields(entry)
			if len(fields) == 0 {
				continue
			}
			head := strings.ToUpper(fields[0])
			if head == "DIRECT" {
				// PAC explicitly directs traffic before any proxy entry.
				return nil, nil
			}
			if len(fields) >= 2 {
				addr := strings.TrimSpace(fields[1])
				switch head {
				case "PROXY", "HTTP":
					candidate = ensureProxyScheme(addr, "http")
				case "HTTPS":
					candidate = ensureProxyScheme(addr, "https")
				case "SOCKS", "SOCKS4", "SOCKS5":
					candidate = ensureProxyScheme(addr, "socks5")
				default:
					candidate = entry
				}
			} else {
				candidate = entry
			}
			if candidate != "" {
				break
			}
		}
	}

	if candidate == "" {
		return nil, nil
	}
	if !strings.Contains(candidate, "://") {
		candidate = "http://" + candidate
	}
	u, err := url.Parse(candidate)
	if err != nil || u.Host == "" {
		return nil, nil
	}
	return u, nil
}

func hasPACDirectivePrefix(entry string) bool {
	fields := strings.Fields(entry)
	if len(fields) == 0 {
		return false
	}
	switch strings.ToUpper(fields[0]) {
	case "DIRECT", "PROXY", "HTTP", "HTTPS", "SOCKS", "SOCKS4", "SOCKS5":
		return true
	default:
		return false
	}
}

func ensureProxyScheme(addr, defaultScheme string) string {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return ""
	}
	if strings.Contains(addr, "://") {
		return addr
	}
	return defaultScheme + "://" + addr
}

func splitProxyEntries(raw string) []string {
	var out []string
	for _, seg := range strings.Split(raw, ";") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		fields := strings.Fields(seg)
		if len(fields) == 0 {
			continue
		}
		head := strings.ToUpper(fields[0])
		switch head {
		case "DIRECT":
			out = append(out, "DIRECT")
		case "PROXY", "HTTP", "HTTPS", "SOCKS", "SOCKS4", "SOCKS5":
			if len(fields) >= 2 {
				out = append(out, head+" "+fields[1])
			}
		default:
			// Whitespace-separated entries (e.g. "http=127.0.0.1:7890 https=127.0.0.1:7891" or "127.0.0.1:7890 127.0.0.1:7891")
			out = append(out, fields...)
		}
	}
	return out
}

// matchesProxyOverride checks Windows ProxyOverride / WinHTTP ProxyBypass patterns
// (semicolon- or whitespace-separated, supporting *, <local>, <-loopback>, and IPv6 literals).
func matchesProxyOverride(host, override string) bool {
	if strings.TrimSpace(override) == "" {
		return false
	}
	h := normalizeOverrideHost(host)
	if h == "" {
		return false
	}
	hostIP := net.ParseIP(h)
	hostIsLoopback := isLoopbackHost(h)

	tokens := strings.FieldsFunc(override, func(r rune) bool {
		return r == ';' || r == ' ' || r == '\t' || r == '\r' || r == '\n'
	})

	disableLoopback := false
	for _, rawTok := range tokens {
		if strings.EqualFold(strings.TrimSpace(rawTok), "<-loopback>") {
			disableLoopback = true
			break
		}
	}

	for _, rawTok := range tokens {
		p := strings.ToLower(strings.TrimSpace(rawTok))
		if p == "" || p == "<-loopback>" {
			continue
		}
		if p == "<local>" {
			// Bare IPv6 addresses contain ":" and no "."; they are NOT short local hostnames.
			if disableLoopback && hostIsLoopback {
				continue
			}
			if !strings.Contains(h, ".") && !strings.Contains(h, ":") {
				return true
			}
			continue
		}
		// Strip optional scheme prefix in override patterns (e.g. "http://*.local")
		if idx := strings.Index(p, "://"); idx >= 0 {
			p = p[idx+3:]
		}
		// Strip optional path suffix if present
		if slash := strings.IndexByte(p, '/'); slash >= 0 {
			p = p[:slash]
		}
		p = normalizeOverridePatternHost(p)
		if p == "" {
			continue
		}
		if hostIP != nil && !strings.Contains(p, "*") {
			if patIP := net.ParseIP(p); patIP != nil && hostIP.Equal(patIP) {
				return true
			}
		}
		if wildcardMatch(p, h) {
			return true
		}
	}
	return false
}

func normalizeOverrideHost(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	return h
}

func normalizeOverridePatternHost(p string) string {
	p = strings.ToLower(strings.TrimSpace(p))
	if strings.HasPrefix(p, "[") {
		if closeIdx := strings.IndexByte(p, ']'); closeIdx > 0 {
			// "[::1]" or "[::1]:8080" -> "::1"
			return p[1:closeIdx]
		}
		return p
	}
	// Only strip :port when there is exactly one colon (IPv4/hostname:port).
	// Bare IPv6 literals or IPv6 wildcard patterns (e.g. "::1", "2001:db8::1", "fe80::*")
	// contain at least two colons and must NEVER be truncated at ':'.
	if strings.Count(p, ":") == 1 {
		colon := strings.IndexByte(p, ':')
		if colon > 0 {
			return p[:colon]
		}
	}
	return p
}

func wildcardMatch(pattern, s string) bool {
	if pattern == "*" {
		return true
	}
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	rem := s[len(parts[0]):]
	for i := 1; i < len(parts)-1; i++ {
		idx := strings.Index(rem, parts[i])
		if idx < 0 {
			return false
		}
		rem = rem[idx+len(parts[i]):]
	}
	return strings.HasSuffix(rem, parts[len(parts)-1])
}

func resolvePACProxy(target *url.URL, pacURL string) (*url.URL, error) {
	u, _ := resolvePACProxyWithStatus(target, pacURL)
	return u, nil
}

func resolvePACProxyWithStatus(target *url.URL, pacURL string) (*url.URL, bool) {
	key := pacCacheKey{
		pacURL: pacURL,
		scheme: strings.ToLower(target.Scheme),
		host:   strings.ToLower(target.Hostname()),
	}
	now := time.Now()
	pacCacheMu.Lock()
	if entry, ok := pacCache[key]; ok && now.Before(entry.expiresAt) {
		pacCacheMu.Unlock()
		return cloneURL(entry.proxyURL), true
	}
	pacCacheMu.Unlock()

	hSess := getWinHTTPSession()
	if hSess == 0 {
		return nil, false
	}
	targetPtr, err := windows.UTF16PtrFromString(target.String())
	if err != nil {
		return nil, false
	}

	var opts winHTTPAutoProxyOptions
	opts.AutoLogonIfChallenged = 1
	var pacPtr *uint16
	if pacURL != "" {
		pacPtr, err = windows.UTF16PtrFromString(pacURL)
		if err != nil {
			return nil, false
		}
		opts.Flags = winHTTPFlagAutoProxyConfigURL
		opts.AutoConfigURL = pacPtr
	} else {
		opts.Flags = winHTTPFlagAutoProxyAutoDetect
		opts.AutoDetectFlags = winHTTPAutoDetectDHCP | winHTTPAutoDetectDNS
	}

	var info winHTTPProxyInfo
	r, _, _ := procWinHttpGetProxyForUrl.Call(
		hSess,
		uintptr(unsafe.Pointer(targetPtr)),
		uintptr(unsafe.Pointer(&opts)),
		uintptr(unsafe.Pointer(&info)),
	)
	if r == 0 {
		// Cache WPAD misses briefly to avoid repeated DHCP/DNS stalls per request.
		if pacURL == "" {
			storePACCache(key, nil)
		}
		return nil, false
	}
	defer func() {
		if info.Proxy != nil {
			procGlobalFree.Call(uintptr(unsafe.Pointer(info.Proxy)))
		}
		if info.ProxyBypass != nil {
			procGlobalFree.Call(uintptr(unsafe.Pointer(info.ProxyBypass)))
		}
	}()

	var resolved *url.URL
	if info.AccessType == winHTTPAccessTypeNamedProxy && info.Proxy != nil {
		bypassed := false
		if info.ProxyBypass != nil {
			bypass := windows.UTF16PtrToString(info.ProxyBypass)
			if matchesProxyOverride(target.Hostname(), bypass) {
				bypassed = true
			}
		}
		if !bypassed {
			proxyStr := windows.UTF16PtrToString(info.Proxy)
			resolved, _ = parseWindowsProxyServer(proxyStr, target.Scheme)
		}
	}

	storePACCache(key, resolved)
	return cloneURL(resolved), true
}

func storePACCache(key pacCacheKey, proxyURL *url.URL) {
	now := time.Now()
	pacCacheMu.Lock()
	if len(pacCache) >= pacCacheMaxEntries {
		for k, v := range pacCache {
			if !now.Before(v.expiresAt) {
				delete(pacCache, k)
			}
		}
		if len(pacCache) >= pacCacheMaxEntries {
			pacCache = map[pacCacheKey]pacCacheEntry{}
		}
	}
	pacCache[key] = pacCacheEntry{
		proxyURL:  cloneURL(proxyURL),
		expiresAt: now.Add(pacCacheTTL),
	}
	pacCacheMu.Unlock()
}

// NewHTTPTransport returns a hardened http.Transport wired to Windows system proxy resolution.
func NewHTTPTransport(tlsCfg *tls.Config) *http.Transport {
	tr := &http.Transport{
		Proxy:                 SystemProxyURL,
		DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 2 * time.Second,
	}
	if tlsCfg != nil {
		tr.TLSClientConfig = tlsCfg.Clone()
	} else {
		tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	return tr
}

// DialThroughSystemProxy establishes a TCP (and TLS for https) connection to target,
// transparently routing through HTTP CONNECT or SOCKS5 when a Windows system/env proxy applies.
// Preserves pre-request connection verification (for catalog 10-minute cooldown booking).
func DialThroughSystemProxy(ctx context.Context, target *url.URL, tlsCfg *tls.Config) (net.Conn, error) {
	if target == nil {
		return nil, errors.New("nil target URL")
	}
	host := target.Hostname()
	port := target.Port()
	if port == "" {
		if strings.EqualFold(target.Scheme, "https") {
			port = "443"
		} else {
			port = "80"
		}
	}
	targetAddr := net.JoinHostPort(host, port)

	var proxyURL *url.URL
	if dummyReq, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil); err == nil {
		proxyURL, _ = SystemProxyURL(dummyReq)
	}

	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	var rawConn net.Conn
	var err error

	if proxyURL == nil {
		rawConn, err = dialer.DialContext(ctx, "tcp", targetAddr)
	} else {
		switch strings.ToLower(proxyURL.Scheme) {
		case "socks5", "socks5h":
			var auth *proxy.Auth
			if proxyURL.User != nil {
				pwd, _ := proxyURL.User.Password()
				auth = &proxy.Auth{User: proxyURL.User.Username(), Password: pwd}
			}
			sd, sErr := proxy.SOCKS5("tcp", proxyURL.Host, auth, dialer)
			if sErr != nil {
				return nil, sErr
			}
			if cd, ok := sd.(proxy.ContextDialer); ok {
				rawConn, err = cd.DialContext(ctx, "tcp", targetAddr)
			} else {
				rawConn, err = sd.Dial("tcp", targetAddr)
			}
		case "http", "https":
			rawConn, err = dialHTTPConnectProxy(ctx, dialer, proxyURL, targetAddr)
		default:
			rawConn, err = dialer.DialContext(ctx, "tcp", targetAddr)
		}
	}
	if err != nil {
		return nil, err
	}

	if strings.EqualFold(target.Scheme, "https") {
		cfg := &tls.Config{
			ServerName: host,
			MinVersion: tls.VersionTLS12,
		}
		if tlsCfg != nil {
			cfg = tlsCfg.Clone()
			if cfg.ServerName == "" {
				cfg.ServerName = host
			}
		}
		tlsConn := tls.Client(rawConn, cfg)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			_ = rawConn.Close()
			return nil, err
		}
		return tlsConn, nil
	}
	return rawConn, nil
}

func dialHTTPConnectProxy(ctx context.Context, dialer *net.Dialer, proxyURL *url.URL, targetAddr string) (net.Conn, error) {
	proxyAddr := proxyURL.Host
	if proxyURL.Port() == "" {
		if strings.EqualFold(proxyURL.Scheme, "https") {
			proxyAddr = net.JoinHostPort(proxyURL.Hostname(), "443")
		} else {
			proxyAddr = net.JoinHostPort(proxyURL.Hostname(), "80")
		}
	}
	conn, err := dialer.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(proxyURL.Scheme, "https") {
		tc := tls.Client(conn, &tls.Config{ServerName: proxyURL.Hostname(), MinVersion: tls.VersionTLS12})
		if err := tc.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, err
		}
		conn = tc
	}

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	}

	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	var reqBuf strings.Builder
	fmt.Fprintf(&reqBuf, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Connection: keep-alive\r\n", targetAddr, targetAddr)
	if proxyURL.User != nil {
		creds := proxyURL.User.Username()
		if pwd, hasPwd := proxyURL.User.Password(); hasPwd {
			creds += ":" + pwd
		}
		fmt.Fprintf(&reqBuf, "Proxy-Authorization: Basic %s\r\n", base64.StdEncoding.EncodeToString([]byte(creds)))
	}
	reqBuf.WriteString("\r\n")

	if _, err := conn.Write([]byte(reqBuf.String())); err != nil {
		_ = conn.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}

	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, fmt.Errorf("proxy CONNECT returned HTTP %d", resp.StatusCode)
	}

	if !stopCancel() {
		_ = conn.Close()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, context.Canceled
	}
	_ = conn.SetDeadline(time.Time{})

	// If the proxy pipelined any bytes beyond the CONNECT response headers, preserve them.
	if br.Buffered() > 0 {
		return &bufferedConn{Conn: conn, br: br}, nil
	}
	return conn, nil
}

type bufferedConn struct {
	net.Conn
	br *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) {
	return c.br.Read(p)
}
