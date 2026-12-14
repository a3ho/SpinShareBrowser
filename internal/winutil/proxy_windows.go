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
	"strings"
	"time"
	"unsafe"

	"golang.org/x/net/proxy"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	modWinHTTP                  = windows.NewLazySystemDLL("winhttp.dll")
	procWinHttpOpen             = modWinHTTP.NewProc("WinHttpOpen")
	procWinHttpCloseHandle      = modWinHTTP.NewProc("WinHttpCloseHandle")
	procWinHttpGetProxyForUrl   = modWinHTTP.NewProc("WinHttpGetProxyForUrl")
	procGlobalFree              = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalFree")
)

const (
	winHTTPFlagAutoProxyAutoDetect = 0x00000001
	winHTTPFlagAutoProxyConfigURL  = 0x00000002
	winHTTPAutoDetectDHCP          = 0x00000001
	winHTTPAutoDetectDNS           = 0x00000002
	winHTTPAccessTypeNamedProxy    = 3
)

type winHTTPAutoProxyOptions struct {
	Flags                uint32
	AutoDetectFlags      uint32
	AutoConfigURL        *uint16
	Reserved             uintptr
	ReservedLen          uint32
	AutoLogonIfChallenged int32
}

type winHTTPProxyInfo struct {
	AccessType  uint32
	Proxy       *uint16
	ProxyBypass *uint16
}

// isLoopbackHost reports whether host is localhost or a loopback IP literal.
func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

// SystemProxyURL resolves the proxy URL for req using:
//  1. Loopback bypass (127.0.0.1 / ::1 / localhost always direct)
//  2. Standard environment variables (HTTP_PROXY / HTTPS_PROXY / NO_PROXY)
//  3. Windows Internet Settings registry (ProxyEnable + ProxyServer + ProxyOverride)
//  4. Windows PAC AutoConfigURL via WinHttpGetProxyForUrl (when configured)
func SystemProxyURL(req *http.Request) (*url.URL, error) {
	if req == nil || req.URL == nil {
		return nil, nil
	}
	if isLoopbackHost(req.URL.Hostname()) {
		return nil, nil
	}
	if envProxy, err := http.ProxyFromEnvironment(req); err == nil && envProxy != nil {
		return envProxy, nil
	}
	return resolveWindowsSystemProxy(req.URL)
}

func resolveWindowsSystemProxy(target *url.URL) (*url.URL, error) {
	key, err := registry.OpenKey(
		registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Internet Settings`,
		registry.QUERY_VALUE,
	)
	if err != nil {
		return nil, nil
	}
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

	autoURL, _, err := key.GetStringValue("AutoConfigURL")
	if err == nil && strings.TrimSpace(autoURL) != "" {
		return resolvePACProxy(target, strings.TrimSpace(autoURL))
	}
	return nil, nil
}

// parseWindowsProxyServer parses Windows ProxyServer strings such as:
//   - "127.0.0.1:7897"
//   - "http://127.0.0.1:7897"
//   - "http=127.0.0.1:7897;https=127.0.0.1:7897;socks=127.0.0.1:7898"
func parseWindowsProxyServer(raw, targetScheme string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	wantScheme := strings.ToLower(strings.TrimSpace(targetScheme))
	if wantScheme == "" {
		wantScheme = "https"
	}

	var candidate string
	var fallbackSocks string
	if strings.Contains(raw, "=") {
		for _, part := range strings.Split(raw, ";") {
			part = strings.TrimSpace(part)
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
			if (k == "socks" || k == "socks5") && fallbackSocks == "" {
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
		// Semi-colon separated list or single host:port
		candidate = strings.TrimSpace(strings.Split(raw, ";")[0])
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

// matchesProxyOverride checks Windows ProxyOverride patterns (semicolon-separated, supporting * and <local>).
func matchesProxyOverride(host, override string) bool {
	if strings.TrimSpace(override) == "" {
		return false
	}
	h := strings.ToLower(strings.TrimSpace(host))
	for _, pat := range strings.Split(override, ";") {
		p := strings.ToLower(strings.TrimSpace(pat))
		if p == "" {
			continue
		}
		if p == "<local>" {
			if !strings.Contains(h, ".") {
				return true
			}
			continue
		}
		// Strip optional scheme prefix in override patterns (e.g. "http://*.local")
		if idx := strings.Index(p, "://"); idx >= 0 {
			p = p[idx+3:]
		}
		// Strip optional port suffix if host has no port
		if colon := strings.LastIndexByte(p, ':'); colon > 0 && !strings.Contains(p, "]") {
			p = p[:colon]
		}
		if wildcardMatch(p, h) {
			return true
		}
	}
	return false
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
	ua, _ := windows.UTF16PtrFromString("SpinShareBrowser")
	hSess, _, _ := procWinHttpOpen.Call(uintptr(unsafe.Pointer(ua)), 1, 0, 0, 0) // WINHTTP_ACCESS_TYPE_NO_PROXY = 1
	if hSess == 0 {
		return nil, nil
	}
	defer procWinHttpCloseHandle.Call(hSess)

	targetPtr, err := windows.UTF16PtrFromString(target.String())
	if err != nil {
		return nil, nil
	}
	pacPtr, err := windows.UTF16PtrFromString(pacURL)
	if err != nil {
		return nil, nil
	}
	opts := winHTTPAutoProxyOptions{
		Flags:                 winHTTPFlagAutoProxyConfigURL,
		AutoConfigURL:         pacPtr,
		AutoLogonIfChallenged: 1,
	}
	var info winHTTPProxyInfo
	r, _, _ := procWinHttpGetProxyForUrl.Call(
		hSess,
		uintptr(unsafe.Pointer(targetPtr)),
		uintptr(unsafe.Pointer(&opts)),
		uintptr(unsafe.Pointer(&info)),
	)
	if r == 0 {
		return nil, nil
	}
	defer func() {
		if info.Proxy != nil {
			procGlobalFree.Call(uintptr(unsafe.Pointer(info.Proxy)))
		}
		if info.ProxyBypass != nil {
			procGlobalFree.Call(uintptr(unsafe.Pointer(info.ProxyBypass)))
		}
	}()
	if info.AccessType != winHTTPAccessTypeNamedProxy || info.Proxy == nil {
		return nil, nil
	}
	proxyStr := windows.UTF16PtrToString(info.Proxy)
	return parseWindowsProxyServer(proxyStr, target.Scheme)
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
		return nil, err
	}

	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, fmt.Errorf("proxy CONNECT returned HTTP %d", resp.StatusCode)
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
