package config

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/winutil"
)

const (
	ConfigFileName    = "config.json"
	RuntimeFileName   = "runtime.json"
	MaxConfigBytes    = 16384
	MaxRuntimeBytes   = 4096
	CurrentSchemaVer  = 2
	LegacySchemaVer   = 1
	RuntimeSchemaVer  = 2
	LegacyRuntimeVer  = 1
)

var (
	ErrInvalidConfig      = errors.New("invalid config")
	ErrInvalidRuntime     = errors.New("invalid runtime")
	ErrSettingsChanged    = errors.New("settings_changed")
	ErrDirectoryOverlap   = errors.New("directory_overlap")
	ErrConfirmRequired    = errors.New("directory_confirmation_required")
	ErrInvalidRevision    = errors.New("invalid_revision")
)

// WindowSize stores the last saved normal window geometry and maximized flag.
type WindowSize struct {
	Width     int  `json:"width"`
	Height    int  `json:"height"`
	Maximized bool `json:"maximized"`
}

// Config is the v3 schemaVersion 2 persisted application configuration.
// Unlike v2.4.0 (schemaVersion 1), no persistent plaintext API token is stored on disk.
type Config struct {
	SchemaVersion             int         `json:"schemaVersion"`
	CustomDirectory           *string     `json:"customDirectory"`
	Revision                  string      `json:"revision"`
	Language                  string      `json:"language"`
	CloseBehavior             string      `json:"closeBehavior"`
	TrayNoticeShown           bool        `json:"trayNoticeShown"`
	PlayerShortcutHintShown   bool        `json:"playerShortcutHintShown"`
	InstallDirectoryConfirmed bool        `json:"installDirectoryConfirmed"`
	PlayerVolume              float64     `json:"playerVolume"`
	WindowSize                *WindowSize `json:"windowSize"`
	AutoUpdateCharts          bool        `json:"autoUpdateCharts"`
	LoginPromptDismissed      bool        `json:"loginPromptDismissed"`
}

// DefaultConfig returns a fresh Config with canonical defaults and a random 32-hex revision.
func DefaultConfig() (Config, error) {
	rev, err := fsguard.RandomHex(16)
	if err != nil {
		return Config{}, err
	}
	return Config{
		SchemaVersion:             CurrentSchemaVer,
		CustomDirectory:           nil,
		Revision:                  rev,
		Language:                  "zh-CN",
		CloseBehavior:             "ask",
		TrayNoticeShown:           false,
		PlayerShortcutHintShown:   false,
		InstallDirectoryConfirmed: false,
		PlayerVolume:              1.0,
		WindowSize:                nil,
		AutoUpdateCharts:          false,
		LoginPromptDismissed:      false,
	}, nil
}

// RuntimeInfo represents the active process control metadata written to runtime.json.
// SchemaVersion 2 (v3) uses an ephemeral per-process ControlToken (deleted on clean exit)
// strictly for --maintenance and single-instance wake.
// SchemaVersion 1 (legacy v2.4.0) uses HMAC-SHA256 Signature keyed by legacy config.json token.
type RuntimeInfo struct {
	SchemaVersion int    `json:"schemaVersion"`
	Port          int    `json:"port"`
	PID           int    `json:"pid"`
	InstanceID    string `json:"instanceId"`
	ControlToken  string `json:"controlToken,omitempty"`
	Signature     string `json:"signature,omitempty"`
}

// Store manages thread-safe access and atomic persistence for config.json and runtime.json.
type Store struct {
	mu          sync.RWMutex
	stateDir    string
	installDir  string
	defaultGame string
	tempDir     string
	cfg         Config
}

// NewStore opens or initializes the Config store inside stateDir.
// If stateDir/config.json is a v2.4.0 schemaVersion 1 file, it migrates seamlessly
// to schemaVersion 2, preserving all user settings and removing the plaintext API token.
// On every startup, Revision is rotated to a new random 32-hex value to prevent stale replay.
func NewStore(stateDir, installDir, defaultGameDir string) (*Store, error) {
	cleanState, err := fsguard.ValidateDirectorySyntax(stateDir)
	if err != nil {
		return nil, err
	}
	if err := fsguard.ValidateDirectory(cleanState); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cleanState, 0o700); err != nil {
		return nil, err
	}
	if defaultGameDir == "" {
		defaultGameDir, err = winutil.DefaultGameCustomDir()
		if err != nil {
			return nil, err
		}
	}
	cleanGame, err := fsguard.ValidateDirectorySyntax(defaultGameDir)
	if err != nil {
		return nil, err
	}
	var cleanInstall string
	if installDir != "" {
		cleanInstall, err = fsguard.ValidateDirectorySyntax(installDir)
		if err != nil {
			return nil, err
		}
	}
	tempDir := filepath.Join(cleanState, "Temp")
	if _, err := fsguard.EnsureOwnerMarker(tempDir, "temp"); err != nil {
		return nil, err
	}

	s := &Store{
		stateDir:    cleanState,
		installDir:  cleanInstall,
		defaultGame: cleanGame,
		tempDir:     tempDir,
	}
	if err := s.loadOrInit(); err != nil {
		return nil, err
	}
	return s, nil
}

// StateDir returns the validated state directory path.
func (s *Store) StateDir() string { return s.stateDir }

// TempDir returns the verified app-owned Temp subdirectory path.
func (s *Store) TempDir() string { return s.tempDir }

// InstallDir returns the configured program install directory (may be empty in dev/tests).
func (s *Store) InstallDir() string { return s.installDir }

// DefaultGameDir returns the default Spin Rhythm XD Custom directory.
func (s *Store) DefaultGameDir() string { return s.defaultGame }

// Snapshot returns a copy of the current configuration.
func (s *Store) Snapshot() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneConfig(s.cfg)
}

// TargetDir returns the effective chart installation directory (CustomDirectory or DefaultGameDir).
func (s *Store) TargetDir() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cfg.CustomDirectory != nil && *s.cfg.CustomDirectory != "" {
		return *s.cfg.CustomDirectory
	}
	return s.defaultGame
}

// Revision returns the current settings revision token.
func (s *Store) Revision() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Revision
}

// ValidateTarget checks that dir is syntactically valid, free of reparse points,
// and does not overlap with stateDir or installDir.
func (s *Store) ValidateTarget(dir string) (string, error) {
	clean, err := fsguard.ValidateDirectorySyntax(dir)
	if err != nil {
		return "", err
	}
	if err := fsguard.ValidateDirectory(clean); err != nil {
		return "", err
	}
	if fsguard.PathsOverlap(clean, s.stateDir) {
		return "", fmt.Errorf("%w: target overlaps state directory", ErrDirectoryOverlap)
	}
	if s.installDir != "" && fsguard.PathsOverlap(clean, s.installDir) {
		return "", fmt.Errorf("%w: target overlaps install directory", ErrDirectoryOverlap)
	}
	return clean, nil
}

// SetCustomDirectory updates (or resets to default when dir == nil) the chart directory,
// validating expectedRevision and rotating Revision on success.
func (s *Store) SetCustomDirectory(expectedRevision string, dir *string) (Config, error) {
	if !fsguard.IsHex32(expectedRevision) {
		return Config{}, ErrInvalidRevision
	}
	var cleaned *string
	if dir != nil {
		c, err := s.ValidateTarget(*dir)
		if err != nil {
			return Config{}, err
		}
		cleaned = &c
	} else {
		if _, err := s.ValidateTarget(s.defaultGame); err != nil {
			return Config{}, err
		}
	}
	newRev, err := fsguard.RandomHex(16)
	if err != nil {
		return Config{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.Revision != expectedRevision {
		return Config{}, ErrSettingsChanged
	}
	next := cloneConfig(s.cfg)
	next.CustomDirectory = cleaned
	next.Revision = newRev
	if err := s.persistLocked(next); err != nil {
		return Config{}, err
	}
	s.cfg = next
	return cloneConfig(s.cfg), nil
}

// ConfirmInstallDirectory sets InstallDirectoryConfirmed = true if expectedRevision matches.
func (s *Store) ConfirmInstallDirectory(expectedRevision string) (Config, error) {
	if !fsguard.IsHex32(expectedRevision) {
		return Config{}, ErrInvalidRevision
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.Revision != expectedRevision {
		return Config{}, ErrSettingsChanged
	}
	next := cloneConfig(s.cfg)
	next.InstallDirectoryConfirmed = true
	if err := s.persistLocked(next); err != nil {
		return Config{}, err
	}
	s.cfg = next
	return cloneConfig(s.cfg), nil
}

// SetLanguage updates the UI language ("en" or "zh-CN") without rotating revision.
func (s *Store) SetLanguage(lang string) (Config, error) {
	if lang != "en" && lang != "zh-CN" {
		return Config{}, fmt.Errorf("%w: unsupported language %q", ErrInvalidConfig, lang)
	}
	return s.updateSimple(func(c *Config) { c.Language = lang })
}

// SetCloseBehavior updates closeBehavior ("ask", "exit", or "tray").
func (s *Store) SetCloseBehavior(behavior string) (Config, error) {
	if behavior != "ask" && behavior != "exit" && behavior != "tray" {
		return Config{}, fmt.Errorf("%w: unsupported closeBehavior %q", ErrInvalidConfig, behavior)
	}
	return s.updateSimple(func(c *Config) { c.CloseBehavior = behavior })
}

// SetTrayNoticeShown marks the one-time tray notice as shown.
func (s *Store) SetTrayNoticeShown(shown bool) (Config, error) {
	return s.updateSimple(func(c *Config) { c.TrayNoticeShown = shown })
}

// SetPlayerShortcutHintShown marks the one-time player keyboard shortcut hint as shown.
func (s *Store) SetPlayerShortcutHintShown(shown bool) (Config, error) {
	return s.updateSimple(func(c *Config) { c.PlayerShortcutHintShown = shown })
}

// SetPlayerVolume persists the audio preview volume in [0, 1].
func (s *Store) SetPlayerVolume(vol float64) (Config, error) {
	if math.IsNaN(vol) || math.IsInf(vol, 0) || vol < 0 || vol > 1 {
		return Config{}, fmt.Errorf("%w: volume out of range", ErrInvalidConfig)
	}
	return s.updateSimple(func(c *Config) { c.PlayerVolume = vol })
}

// SetAutoUpdateCharts toggles opt-in installed chart auto-update.
func (s *Store) SetAutoUpdateCharts(enabled bool) (Config, error) {
	return s.updateSimple(func(c *Config) { c.AutoUpdateCharts = enabled })
}

// SetLoginPromptDismissed records whether the user dismissed the initial onboarding sign-in screen.
func (s *Store) SetLoginPromptDismissed(dismissed bool) (Config, error) {
	return s.updateSimple(func(c *Config) { c.LoginPromptDismissed = dismissed })
}

// SetWindowSize saves the window geometry.
func (s *Store) SetWindowSize(ws *WindowSize) (Config, error) {
	if ws != nil {
		if ws.Width < 1 || ws.Width > 32768 || ws.Height < 1 || ws.Height > 32768 {
			return Config{}, fmt.Errorf("%w: windowSize out of bounds", ErrInvalidConfig)
		}
	}
	return s.updateSimple(func(c *Config) {
		if ws == nil {
			c.WindowSize = nil
		} else {
			cp := *ws
			c.WindowSize = &cp
		}
	})
}

func (s *Store) updateSimple(mut func(*Config)) (Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := cloneConfig(s.cfg)
	mut(&next)
	if err := s.persistLocked(next); err != nil {
		return Config{}, err
	}
	s.cfg = next
	return cloneConfig(s.cfg), nil
}

func (s *Store) loadOrInit() error {
	path := filepath.Join(s.stateDir, ConfigFileName)
	raw, err := fsguard.ReadSafeRegularFile(path, MaxConfigBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			cfg, err := DefaultConfig()
			if err != nil {
				return err
			}
			if err := s.persistLocked(cfg); err != nil {
				return err
			}
			s.cfg = cfg
			return nil
		}
		return err
	}

	cfg, err := ParseConfigBytes(raw)
	if err != nil {
		return err
	}
	// Rotate revision on startup so stale clients cannot replay pre-restart revisions.
	newRev, err := fsguard.RandomHex(16)
	if err != nil {
		return err
	}
	cfg.Revision = newRev
	cfg.SchemaVersion = CurrentSchemaVer
	if err := s.persistLocked(cfg); err != nil {
		return err
	}
	s.cfg = cfg
	return nil
}

func (s *Store) persistLocked(cfg Config) error {
	raw, err := fsguard.MarshalCompactJSON(cfg)
	if err != nil {
		return err
	}
	if len(raw) > MaxConfigBytes {
		return fmt.Errorf("%w: serialized config exceeds %d bytes", ErrInvalidConfig, MaxConfigBytes)
	}
	path := filepath.Join(s.stateDir, ConfigFileName)
	return fsguard.AtomicWriteFile(path, raw, s.tempDir)
}

// ParseConfigBytes validates and parses either v2.4.0 schemaVersion 1 (with legacy token)
// or v3 schemaVersion 2 (without token), returning a normalized Config.
func ParseConfigBytes(raw []byte) (Config, error) {
	if len(raw) > MaxConfigBytes {
		return Config{}, fmt.Errorf("%w: exceeds max size", ErrInvalidConfig)
	}
	var obj map[string]json.RawMessage
	if err := fsguard.DecodeStrictJSON(raw, &obj); err != nil {
		return Config{}, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}

	var schemaVer int
	if v, ok := obj["schemaVersion"]; !ok || json.Unmarshal(v, &schemaVer) != nil {
		return Config{}, fmt.Errorf("%w: missing or invalid schemaVersion", ErrInvalidConfig)
	}
	if schemaVer != LegacySchemaVer && schemaVer != CurrentSchemaVer {
		return Config{}, fmt.Errorf("%w: unsupported schemaVersion %d", ErrInvalidConfig, schemaVer)
	}

	allowed := map[string]bool{
		"schemaVersion":             true,
		"customDirectory":           true,
		"revision":                  true,
		"language":                  true,
		"closeBehavior":             true,
		"trayNoticeShown":           true,
		"playerShortcutHintShown":   true,
		"installDirectoryConfirmed": true,
		"playerVolume":              true,
		"windowSize":                true,
		"autoUpdateCharts":          true,
		"loginPromptDismissed":      true,
	}
	if schemaVer == LegacySchemaVer {
		allowed["token"] = true
	}
	for k := range obj {
		if !allowed[k] {
			return Config{}, fmt.Errorf("%w: unexpected field %q", ErrInvalidConfig, k)
		}
	}
	// Core required keys must be present.
	for _, req := range []string{"schemaVersion", "customDirectory", "revision"} {
		if _, ok := obj[req]; !ok {
			return Config{}, fmt.Errorf("%w: missing required field %q", ErrInvalidConfig, req)
		}
	}
	if schemaVer == LegacySchemaVer {
		tokRaw, ok := obj["token"]
		if !ok {
			return Config{}, fmt.Errorf("%w: legacy config missing token", ErrInvalidConfig)
		}
		var tok string
		if err := json.Unmarshal(tokRaw, &tok); err != nil || !fsguard.IsHex64(tok) {
			return Config{}, fmt.Errorf("%w: invalid legacy token", ErrInvalidConfig)
		}
	}

	cfg, err := DefaultConfig()
	if err != nil {
		return Config{}, err
	}
	cfg.SchemaVersion = schemaVer

	if err := json.Unmarshal(obj["revision"], &cfg.Revision); err != nil || !fsguard.IsHex32(cfg.Revision) {
		return Config{}, fmt.Errorf("%w: invalid revision", ErrInvalidConfig)
	}
	if string(obj["customDirectory"]) != "null" {
		var dir string
		if err := json.Unmarshal(obj["customDirectory"], &dir); err != nil || dir == "" {
			return Config{}, fmt.Errorf("%w: invalid customDirectory", ErrInvalidConfig)
		}
		clean, err := validateCustomDirSyntaxOffline(dir)
		if err != nil {
			return Config{}, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
		}
		// Only validate pure path syntax at config-load / maintenance time so an unplugged
		// external drive never blocks app startup or uninstallation. Real-time drive-type,
		// disk & reparse-point safety is enforced by ValidateTarget at every operation site.
		cfg.CustomDirectory = &clean
	}
	if v, ok := obj["language"]; ok {
		if err := json.Unmarshal(v, &cfg.Language); err != nil || (cfg.Language != "en" && cfg.Language != "zh-CN") {
			return Config{}, fmt.Errorf("%w: invalid language", ErrInvalidConfig)
		}
	}
	if v, ok := obj["closeBehavior"]; ok {
		if err := json.Unmarshal(v, &cfg.CloseBehavior); err != nil || (cfg.CloseBehavior != "ask" && cfg.CloseBehavior != "exit" && cfg.CloseBehavior != "tray") {
			return Config{}, fmt.Errorf("%w: invalid closeBehavior", ErrInvalidConfig)
		}
	}
	if v, ok := obj["trayNoticeShown"]; ok {
		if err := json.Unmarshal(v, &cfg.TrayNoticeShown); err != nil {
			return Config{}, fmt.Errorf("%w: invalid trayNoticeShown", ErrInvalidConfig)
		}
	}
	if v, ok := obj["playerShortcutHintShown"]; ok {
		if err := json.Unmarshal(v, &cfg.PlayerShortcutHintShown); err != nil {
			return Config{}, fmt.Errorf("%w: invalid playerShortcutHintShown", ErrInvalidConfig)
		}
	}
	if v, ok := obj["installDirectoryConfirmed"]; ok {
		if err := json.Unmarshal(v, &cfg.InstallDirectoryConfirmed); err != nil {
			return Config{}, fmt.Errorf("%w: invalid installDirectoryConfirmed", ErrInvalidConfig)
		}
	}
	if v, ok := obj["autoUpdateCharts"]; ok {
		if err := json.Unmarshal(v, &cfg.AutoUpdateCharts); err != nil {
			return Config{}, fmt.Errorf("%w: invalid autoUpdateCharts", ErrInvalidConfig)
		}
	}
	if v, ok := obj["loginPromptDismissed"]; ok {
		if err := json.Unmarshal(v, &cfg.LoginPromptDismissed); err != nil {
			return Config{}, fmt.Errorf("%w: invalid loginPromptDismissed", ErrInvalidConfig)
		}
	}
	if v, ok := obj["playerVolume"]; ok {
		var vol float64
		if err := json.Unmarshal(v, &vol); err != nil || math.IsNaN(vol) || math.IsInf(vol, 0) || vol < 0 || vol > 1 {
			return Config{}, fmt.Errorf("%w: invalid playerVolume", ErrInvalidConfig)
		}
		cfg.PlayerVolume = vol
	}
	if v, ok := obj["windowSize"]; ok && string(v) != "null" {
		var wsObj map[string]json.RawMessage
		if err := fsguard.DecodeStrictJSON(v, &wsObj); err == nil && len(wsObj) == 3 {
			var ws WindowSize
			if json.Unmarshal(wsObj["width"], &ws.Width) == nil &&
				json.Unmarshal(wsObj["height"], &ws.Height) == nil &&
				json.Unmarshal(wsObj["maximized"], &ws.Maximized) == nil &&
				ws.Width >= 1 && ws.Width <= 32768 && ws.Height >= 1 && ws.Height <= 32768 {
				cfg.WindowSize = &ws
			}
		}
	}
	return cfg, nil
}

// ReadLegacyToken reads the legacy v2.4.0 config.json token if present (used ONLY by
// --maintenance prepare during live v2.4.0 -> v3.0.0 upgrade to verify v2.4.0 runtime.json).
func ReadLegacyToken(stateDir string) (string, error) {
	path := filepath.Join(stateDir, ConfigFileName)
	raw, err := fsguard.ReadSafeRegularFile(path, MaxConfigBytes)
	if err != nil {
		return "", err
	}
	var obj map[string]json.RawMessage
	if err := fsguard.DecodeStrictJSON(raw, &obj); err != nil {
		return "", err
	}
	tokRaw, ok := obj["token"]
	if !ok {
		return "", nil
	}
	var tok string
	if err := json.Unmarshal(tokRaw, &tok); err != nil || !fsguard.IsHex64(tok) {
		return "", ErrInvalidConfig
	}
	return tok, nil
}

// WriteRuntime atomically writes v3 runtime.json (schemaVersion 2) with an ephemeral controlToken.
func WriteRuntime(stateDir, tempDir string, rt RuntimeInfo) error {
	if rt.SchemaVersion != RuntimeSchemaVer || rt.Port < 1024 || rt.Port > 65535 ||
		rt.PID <= 0 || !fsguard.IsHex32(rt.InstanceID) || !fsguard.IsHex64(rt.ControlToken) {
		return ErrInvalidRuntime
	}
	rt.Signature = ""
	raw, err := fsguard.MarshalCompactJSON(rt)
	if err != nil {
		return err
	}
	if len(raw) > MaxRuntimeBytes {
		return ErrInvalidRuntime
	}
	return fsguard.AtomicWriteFile(filepath.Join(stateDir, RuntimeFileName), raw, tempDir)
}

// ReadRuntime reads and validates runtime.json, supporting both v3 (schemaVersion 2)
// and legacy v2.4.0 (schemaVersion 1, verified with legacyToken HMAC-SHA256).
func ReadRuntime(stateDir, legacyToken string) (RuntimeInfo, error) {
	path := filepath.Join(stateDir, RuntimeFileName)
	raw, err := fsguard.ReadSafeRegularFile(path, MaxRuntimeBytes)
	if err != nil {
		return RuntimeInfo{}, err
	}
	return ParseRuntimeBytes(raw, legacyToken)
}

// ParseRuntimeBytes validates raw runtime.json bytes.
func ParseRuntimeBytes(raw []byte, legacyToken string) (RuntimeInfo, error) {
	if len(raw) > MaxRuntimeBytes {
		return RuntimeInfo{}, ErrInvalidRuntime
	}
	var obj map[string]json.RawMessage
	if err := fsguard.DecodeStrictJSON(raw, &obj); err != nil {
		return RuntimeInfo{}, fmt.Errorf("%w: %v", ErrInvalidRuntime, err)
	}
	var ver int
	if v, ok := obj["schemaVersion"]; !ok || json.Unmarshal(v, &ver) != nil {
		return RuntimeInfo{}, ErrInvalidRuntime
	}
	var rt RuntimeInfo
	rt.SchemaVersion = ver
	if v, ok := obj["port"]; !ok || json.Unmarshal(v, &rt.Port) != nil || rt.Port < 1024 || rt.Port > 65535 {
		return RuntimeInfo{}, ErrInvalidRuntime
	}
	if v, ok := obj["pid"]; !ok || json.Unmarshal(v, &rt.PID) != nil || rt.PID <= 0 {
		return RuntimeInfo{}, ErrInvalidRuntime
	}
	if v, ok := obj["instanceId"]; !ok || json.Unmarshal(v, &rt.InstanceID) != nil || !fsguard.IsHex32(rt.InstanceID) {
		return RuntimeInfo{}, ErrInvalidRuntime
	}
	switch ver {
	case RuntimeSchemaVer:
		if len(obj) != 5 {
			return RuntimeInfo{}, ErrInvalidRuntime
		}
		if v, ok := obj["controlToken"]; !ok || json.Unmarshal(v, &rt.ControlToken) != nil || !fsguard.IsHex64(rt.ControlToken) {
			return RuntimeInfo{}, ErrInvalidRuntime
		}
		return rt, nil
	case LegacyRuntimeVer:
		if len(obj) != 5 {
			return RuntimeInfo{}, ErrInvalidRuntime
		}
		if v, ok := obj["signature"]; !ok || json.Unmarshal(v, &rt.Signature) != nil || !fsguard.IsHex64(rt.Signature) {
			return RuntimeInfo{}, ErrInvalidRuntime
		}
		if !fsguard.IsHex64(legacyToken) {
			return RuntimeInfo{}, ErrInvalidRuntime
		}
		expected := SignLegacyRuntime(rt.SchemaVersion, rt.Port, rt.PID, rt.InstanceID, legacyToken)
		if !hmac.Equal([]byte(expected), []byte(rt.Signature)) {
			return RuntimeInfo{}, ErrInvalidRuntime
		}
		rt.ControlToken = legacyToken
		return rt, nil
	default:
		return RuntimeInfo{}, ErrInvalidRuntime
	}
}

// SignLegacyRuntime computes the v2.4.0 HMAC-SHA256 signature over compact runtime fields.
func SignLegacyRuntime(schemaVer, port, pid int, instanceID, token string) string {
	type payload struct {
		SchemaVersion int    `json:"schemaVersion"`
		Port          int    `json:"port"`
		PID           int    `json:"pid"`
		InstanceID    string `json:"instanceId"`
	}
	raw, _ := fsguard.MarshalCompactJSON(payload{
		SchemaVersion: schemaVer,
		Port:          port,
		PID:           pid,
		InstanceID:    instanceID,
	})
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write(raw)
	return hex.EncodeToString(mac.Sum(nil))
}

// RemoveOwnRuntime deletes stateDir/runtime.json only if it still matches this process's instanceId and pid.
func RemoveOwnRuntime(stateDir, instanceID string, pid int) {
	rt, err := ReadRuntime(stateDir, "")
	if err != nil {
		return
	}
	if rt.InstanceID == instanceID && rt.PID == pid {
		_ = os.Remove(filepath.Join(stateDir, RuntimeFileName))
	}
}

func validateCustomDirSyntaxOffline(raw string) (string, error) {
	clean, err := fsguard.ValidateDirectorySyntax(raw)
	if err == nil {
		return clean, nil
	}
	// fsguard.ValidateDirectorySyntax checks all syntax rules first and only queries
	// GetDriveTypeW at the very end; if the drive is currently unplugged/offline,
	// accept the already-validated syntax cleanly without touching the drive.
	if !errors.Is(err, fsguard.ErrDisallowedDrive) {
		return "", err
	}
	if len(raw) < 3 {
		return "", err
	}
	anchor := strings.ToUpper(raw[:1]) + `:\`
	parts := strings.FieldsFunc(raw[3:], func(r rune) bool { return r == '\\' || r == '/' })
	if len(parts) == 0 {
		return "", err
	}
	return anchor + strings.Join(parts, `\`), nil
}

func cloneConfig(c Config) Config {
	out := c
	if c.CustomDirectory != nil {
		d := *c.CustomDirectory
		out.CustomDirectory = &d
	}
	if c.WindowSize != nil {
		w := *c.WindowSize
		out.WindowSize = &w
	}
	return out
}
