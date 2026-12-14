package winutil

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

var ErrInvalidExternalURL = errors.New("invalid external URL")

// ValidateExternalURL verifies that raw is a safe http/https URL suitable for
// launching in the user's default browser. Matches v2.4.0 external_url_allowed
// hardening: rejects credentials, backslashes, whitespace, control/format chars,
// IPv6 zone IDs, shorthand/octal/hex IPv4 literals, and malformed host labels.
func ValidateExternalURL(raw string) (string, error) {
	if raw == "" || len(raw) > 8192 {
		return "", ErrInvalidExternalURL
	}
	if strings.ContainsRune(raw, '\\') {
		return "", ErrInvalidExternalURL
	}
	for _, r := range raw {
		if unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Cs, r) {
			return "", ErrInvalidExternalURL
		}
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", ErrInvalidExternalURL
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", ErrInvalidExternalURL
	}
	if parsed.User != nil || parsed.Host == "" {
		return "", ErrInvalidExternalURL
	}
	host := parsed.Hostname()
	if host == "" {
		return "", ErrInvalidExternalURL
	}
	portStr := parsed.Port()
	if portStr != "" {
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return "", ErrInvalidExternalURL
		}
	}
	// Verify Host has no weird extra formatting (e.g. empty port ":").
	expectedHost := host
	if strings.Contains(host, ":") {
		expectedHost = "[" + host + "]"
	}
	if portStr != "" {
		expectedHost += ":" + portStr
	}
	if !strings.EqualFold(parsed.Host, expectedHost) {
		return "", ErrInvalidExternalURL
	}
	// IPv6 literal check: disallow zone identifiers (%).
	if strings.Contains(host, ":") {
		if strings.ContainsRune(host, '%') {
			return "", ErrInvalidExternalURL
		}
		if ip := net.ParseIP(host); ip == nil {
			return "", ErrInvalidExternalURL
		}
		return raw, nil
	}
	// Hostname or IPv4 check.
	trimmed := strings.TrimSuffix(host, ".")
	if trimmed == "" || len(trimmed) > 253 {
		return "", ErrInvalidExternalURL
	}
	labels := strings.Split(trimmed, ".")
	last := labels[len(labels)-1]
	if isNumericOrHexLabel(last) {
		// Must be strict canonical dotted-decimal IPv4 (no shorthand, octal, or hex).
		if len(labels) != 4 {
			return "", ErrInvalidExternalURL
		}
		for _, lbl := range labels {
			if len(lbl) == 0 || len(lbl) > 3 {
				return "", ErrInvalidExternalURL
			}
			if len(lbl) > 1 && lbl[0] == '0' {
				return "", ErrInvalidExternalURL
			}
			n, err := strconv.Atoi(lbl)
			if err != nil || n < 0 || n > 255 {
				return "", ErrInvalidExternalURL
			}
		}
		return raw, nil
	}
	for _, lbl := range labels {
		if !isValidDNSLabel(lbl) {
			return "", ErrInvalidExternalURL
		}
	}
	return raw, nil
}

func isNumericOrHexLabel(s string) bool {
	if s == "" {
		return false
	}
	if strings.HasPrefix(strings.ToLower(s), "0x") {
		if len(s) == 2 {
			return false
		}
		for _, ch := range s[2:] {
			if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')) {
				return false
			}
		}
		return true
	}
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

func isValidDNSLabel(lbl string) bool {
	if len(lbl) == 0 || len(lbl) > 63 {
		return false
	}
	for i := 0; i < len(lbl); i++ {
		c := lbl[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 || i == len(lbl)-1 {
			if !isAlphaNum {
				return false
			}
		} else if !isAlphaNum && c != '-' {
			return false
		}
	}
	return true
}
