//go:build windows

package winutil

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestParseWindowsProxyServer(t *testing.T) {
	cases := []struct {
		raw    string
		scheme string
		want   string
	}{
		{"127.0.0.1:7897", "https", "http://127.0.0.1:7897"},
		{"http://127.0.0.1:8080", "https", "http://127.0.0.1:8080"},
		{"http=127.0.0.1:7890;https=127.0.0.1:7891;socks=127.0.0.1:7892", "https", "http://127.0.0.1:7891"},
		{"http=127.0.0.1:7890;https=127.0.0.1:7891;socks=127.0.0.1:7892", "http", "http://127.0.0.1:7890"},
		{"http=127.0.0.1:7890 https=127.0.0.1:7891", "https", "http://127.0.0.1:7891"},
		{"http=127.0.0.1:7890 https=127.0.0.1:7891", "http", "http://127.0.0.1:7890"},
		{"127.0.0.1:7897 127.0.0.1:7898", "https", "http://127.0.0.1:7897"},
		{"PROXY 127.0.0.1:8080; DIRECT", "https", "http://127.0.0.1:8080"},
		{"SOCKS 127.0.0.1:1080", "https", "socks5://127.0.0.1:1080"},
		{"SOCKS5 127.0.0.1:1081; DIRECT", "https", "socks5://127.0.0.1:1081"},
		{"HTTPS proxy.example.com:8443", "https", "https://proxy.example.com:8443"},
		{"DIRECT; PROXY 127.0.0.1:8080", "https", ""},
		{"socks=127.0.0.1:1080", "https", "socks5://127.0.0.1:1080"},
		{"", "https", ""},
	}
	for _, tc := range cases {
		got, err := parseWindowsProxyServer(tc.raw, tc.scheme)
		if err != nil {
			t.Fatalf("parseWindowsProxyServer(%q): %v", tc.raw, err)
		}
		gotStr := ""
		if got != nil {
			gotStr = got.String()
		}
		if gotStr != tc.want {
			t.Errorf("parseWindowsProxyServer(%q, %q) = %q, want %q", tc.raw, tc.scheme, gotStr, tc.want)
		}
	}
}

func TestMatchesProxyOverride(t *testing.T) {
	ov := "localhost;127.*;*.local;<local>;192.168.*"
	if !matchesProxyOverride("localhost", ov) {
		t.Fatal("expected localhost to bypass proxy")
	}
	if !matchesProxyOverride("127.0.0.1", ov) {
		t.Fatal("expected 127.0.0.1 to bypass proxy")
	}
	if !matchesProxyOverride("mybox.local", ov) {
		t.Fatal("expected *.local to bypass proxy")
	}
	if !matchesProxyOverride("intranet", ov) {
		t.Fatal("expected <local> short hostname to bypass proxy")
	}
	if matchesProxyOverride("spinsha.re", ov) {
		t.Fatal("spinsha.re must NOT match local proxy override")
	}

	// Bare IPv6 must NOT be treated as <local> short hostname and must NOT be truncated at ':'.
	if matchesProxyOverride("2001:db8::1", "<local>") {
		t.Fatal("bare IPv6 2001:db8::1 must NOT match <local>")
	}
	if !matchesProxyOverride("2001:db8::1", "2001:db8::1;*.local") {
		t.Fatal("expected exact bare IPv6 override to match")
	}
	if !matchesProxyOverride("2001:0db8::1", "2001:db8::1") {
		t.Fatal("expected canonicalized IPv6 literal to match")
	}
	if !matchesProxyOverride("::1", "[::1]:8080") {
		t.Fatal("expected bracketed IPv6 with port to match bare ::1 host")
	}
	if !matchesProxyOverride("fe80::abcd", "fe80::*") {
		t.Fatal("expected IPv6 wildcard fe80::* to match")
	}
	if matchesProxyOverride("2001:db8::2", "2001:db8::1") {
		t.Fatal("different IPv6 address must NOT match")
	}

	// <-loopback> disables implicit loopback matching via <local> and never matches literally.
	if matchesProxyOverride("localhost", "<-loopback>;<local>") {
		t.Fatal("expected <-loopback> to prevent <local> from bypassing localhost")
	}
	if matchesProxyOverride("::1", "<-loopback>;<local>") {
		t.Fatal("expected <-loopback> to prevent bypassing ::1")
	}
	if !matchesProxyOverride("intranet", "<-loopback>;<local>") {
		t.Fatal("expected non-loopback <local> hostname intranet to still bypass")
	}
}

func TestResolveEnvProxyHonorsNoProxyDirectWithoutRegistryFallback(t *testing.T) {
	// Note: Windows environment variable names are case-insensitive; set canonical uppercase names once.
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:7890")
	t.Setenv("NO_PROXY", "spinsha.re,.internal.example")

	uDirect, _ := url.Parse("https://spinsha.re/api/searchCharts")
	got, decided := resolveEnvProxy(uDirect)
	if !decided || got != nil {
		t.Fatalf("resolveEnvProxy(NO_PROXY match) = (%v, %v), want (nil, true)", got, decided)
	}

	uProxied, _ := url.Parse("https://example.org/")
	got, decided = resolveEnvProxy(uProxied)
	if !decided || got == nil || got.String() != "http://127.0.0.1:7890" {
		t.Fatalf("resolveEnvProxy(proxied) = (%v, %v), want (http://127.0.0.1:7890, true)", got, decided)
	}

	// Even when HTTPS_PROXY is unset, an explicit NO_PROXY match must decide direct (no registry fallback).
	t.Setenv("HTTPS_PROXY", "")
	got, decided = resolveEnvProxy(uDirect)
	if !decided || got != nil {
		t.Fatalf("resolveEnvProxy(NO_PROXY only match) = (%v, %v), want (nil, true)", got, decided)
	}
	// Non-matching host when HTTPS_PROXY is unset should leave decision to Windows system proxy.
	got, decided = resolveEnvProxy(uProxied)
	if decided || got != nil {
		t.Fatalf("resolveEnvProxy(NO_PROXY only miss) = (%v, %v), want (nil, false)", got, decided)
	}
}

func TestDialHTTPConnectProxyImmediateCancel(t *testing.T) {
	// Proxy listener accepts TCP connection and deliberately stalls without responding to CONNECT.
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxyLn.Close()

	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := proxyLn.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	defer func() {
		select {
		case c := <-accepted:
			_ = c.Close()
		default:
		}
	}()

	proxyURL, _ := url.Parse("http://" + proxyLn.Addr().String())
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(80*time.Millisecond, cancel)

	start := time.Now()
	_, err = dialHTTPConnectProxy(ctx, &net.Dialer{Timeout: 5 * time.Second}, proxyURL, "spinsha.re:443")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected error after context cancellation")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("dialHTTPConnectProxy took %v to cancel; expected immediate cancellation", elapsed)
	}
}

func TestDialHTTPConnectProxyTunnel(t *testing.T) {
	// Echo backend server.
	backendLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backendLn.Close()
	go func() {
		conn, err := backendLn.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.Copy(conn, conn)
	}()

	// Minimal HTTP CONNECT proxy forwarding to backendLn.
	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxyLn.Close()

	var gotTarget string
	go func() {
		clientConn, err := proxyLn.Accept()
		if err != nil {
			return
		}
		defer clientConn.Close()
		br := bufio.NewReader(clientConn)
		req, err := http.ReadRequest(br)
		if err != nil || req.Method != http.MethodConnect {
			return
		}
		gotTarget = req.Host
		upConn, err := net.DialTimeout("tcp", req.Host, 2*time.Second)
		if err != nil {
			_, _ = io.WriteString(clientConn, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
			return
		}
		defer upConn.Close()
		_, _ = io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() { _, _ = io.Copy(upConn, br) }()
		_, _ = io.Copy(clientConn, upConn)
	}()

	proxyURL, _ := url.Parse("http://" + proxyLn.Addr().String())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tunnel, err := dialHTTPConnectProxy(ctx, &net.Dialer{Timeout: 2 * time.Second}, proxyURL, backendLn.Addr().String())
	if err != nil {
		t.Fatalf("dialHTTPConnectProxy: %v", err)
	}
	defer tunnel.Close()

	const msg = "hello-over-connect-tunnel"
	if _, err := io.WriteString(tunnel, msg); err != nil {
		t.Fatalf("write tunnel: %v", err)
	}
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(tunnel, buf); err != nil {
		t.Fatalf("read tunnel: %v", err)
	}
	if string(buf) != msg {
		t.Fatalf("echo mismatch: got %q want %q", string(buf), msg)
	}
	if !strings.EqualFold(gotTarget, backendLn.Addr().String()) {
		t.Fatalf("proxy CONNECT target = %q, want %q", gotTarget, backendLn.Addr().String())
	}
}
