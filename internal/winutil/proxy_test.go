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
