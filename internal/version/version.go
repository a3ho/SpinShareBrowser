package version

import (
	"strings"
	"sync"
)

const (
	AppID   = "SpinShareBrowser"
	AppName = "SpinShare Browser"
)

var (
	mu      sync.RWMutex
	current = "3.0.1"
)

// Init sets the runtime application version from the embedded VERSION file.
func Init(raw string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return
	}
	mu.Lock()
	current = trimmed
	mu.Unlock()
}

// String returns the current semantic version string (e.g. "3.0.0").
func String() string {
	mu.RLock()
	v := current
	mu.RUnlock()
	return v
}

// UserAgent returns the canonical HTTP User-Agent sent to SpinShare endpoints.
func UserAgent() string {
	return AppID + "/" + String()
}
