package app

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/config"
	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/installer"
)

// ControlHooks binds loopback maintenance / single-instance / smoke endpoints to the host.
type ControlHooks struct {
	ActiveJobs   func() int
	WindowState  func() WindowState
	WindowAction func(action string) error
	ShowWindow   func()
	TryBeginExit func() (active int, ok bool)
	QuitNow      func()
}

// ControlServer exposes a tiny 127.0.0.1-only HTTP server authenticated with an ephemeral
// per-process controlToken stored strictly in runtime.json (deleted on exit, never in config.json).
// Used ONLY by --maintenance prepare/prepare-uninstall, second-instance wake, and hosted CI smoke tests.
type ControlServer struct {
	stateDir   string
	tempDir    string
	instanceID string
	token      string
	port       int
	hooks      ControlHooks
	ln         net.Listener
	srv        *http.Server
	closeOnce  sync.Once
}

// StartControlServer binds 127.0.0.1:0, writes v3 runtime.json, and serves maintenance endpoints.
func StartControlServer(stateDir, tempDir string, hooks ControlHooks) (*ControlServer, error) {
	instanceID, err := fsguard.RandomHex(16)
	if err != nil {
		return nil, err
	}
	controlTok, err := fsguard.RandomHex(32)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := ln.Addr().(*net.TCPAddr).Port

	cs := &ControlServer{
		stateDir:   stateDir,
		tempDir:    tempDir,
		instanceID: instanceID,
		token:      controlTok,
		port:       port,
		hooks:      hooks,
		ln:         ln,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/health", cs.handleHealth)
	mux.HandleFunc("/v1/shutdown", cs.handleShutdown)
	mux.HandleFunc("/v1/desktop/show", cs.handleShow)
	mux.HandleFunc("/v1/desktop/window", cs.handleWindow)
	mux.HandleFunc("/v1/desktop/exit", cs.handleExit)

	cs.srv = &http.Server{
		Handler:           cs.authMiddleware(mux),
		ReadHeaderTimeout: 5 * time.Second,
	}

	rt := config.RuntimeInfo{
		SchemaVersion: config.RuntimeSchemaVer,
		Port:          port,
		PID:           os.Getpid(),
		InstanceID:    instanceID,
		ControlToken:  controlTok,
	}
	if err := config.WriteRuntime(stateDir, tempDir, rt); err != nil {
		_ = ln.Close()
		return nil, err
	}

	go func() {
		_ = cs.srv.Serve(ln)
	}()
	return cs, nil
}

// Port returns the ephemeral loopback port.
func (c *ControlServer) Port() int { return c.port }

// Close shuts down the loopback server and removes our own runtime.json cleanly.
func (c *ControlServer) Close() {
	c.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = c.srv.Shutdown(ctx)
		_ = c.ln.Close()
		config.RemoveOwnRuntime(c.stateDir, c.instanceID, os.Getpid())
	})
}

func (c *ControlServer) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("X-SpinShare-Key")
		if r.Header.Get("X-SpinShare-Native") != "1" ||
			len(key) != len(c.token) ||
			subtle.ConstantTimeCompare([]byte(key), []byte(c.token)) != 1 {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

func (c *ControlServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	active := 0
	if c.hooks.ActiveJobs != nil {
		active = c.hooks.ActiveJobs()
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":         true,
		"pid":        os.Getpid(),
		"instanceId": c.instanceID,
		"activeJobs": active,
	})
}

func (c *ControlServer) handleShutdown(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	c.beginIdleExit(w)
}

func (c *ControlServer) beginIdleExit(w http.ResponseWriter) {
	if c.hooks.TryBeginExit != nil {
		active, ok := c.hooks.TryBeginExit()
		if !ok {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "busy", "activeJobs": active})
			return
		}
	} else if c.hooks.ActiveJobs != nil {
		if active := c.hooks.ActiveJobs(); active > 0 {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "busy", "activeJobs": active})
			return
		}
	}
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	if c.hooks.QuitNow != nil {
		go func() {
			time.Sleep(50 * time.Millisecond)
			c.hooks.QuitNow()
		}()
	}
}

func (c *ControlServer) handleShow(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if c.hooks.ShowWindow != nil {
		go c.hooks.ShowWindow()
	}
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func (c *ControlServer) handleWindow(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		var st WindowState
		if c.hooks.WindowState != nil {
			st = c.hooks.WindowState()
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"window": st})
	case http.MethodPost:
		var body struct {
			Action string `json:"action"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if c.hooks.WindowAction != nil {
			if err := c.hooks.WindowAction(body.Action); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error()})
				return
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (c *ControlServer) handleExit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	c.beginIdleExit(w)
}

// WakeExistingInstance contacts an already-running primary instance via its runtime.json
// loopback control endpoint and requests it to surface its main window.
func WakeExistingInstance(stateDir string) bool {
	legacyTok, _ := config.ReadLegacyToken(stateDir)
	rt, err := config.ReadRuntime(stateDir, legacyTok)
	if err != nil {
		return false
	}
	hc := &http.Client{Timeout: 2 * time.Second}
	healthReq, err := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/v1/health", rt.Port), nil)
	if err != nil {
		return false
	}
	healthReq.Header.Set("Origin", "null")
	healthReq.Header.Set("X-SpinShare-Native", "1")
	healthReq.Header.Set("X-SpinShare-Key", rt.ControlToken)
	resp, err := hc.Do(healthReq)
	if err != nil {
		return false
	}
	var h struct {
		OK         bool   `json:"ok"`
		PID        int    `json:"pid"`
		InstanceID string `json:"instanceId"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&h)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !h.OK || h.PID != rt.PID || h.InstanceID != rt.InstanceID {
		return false
	}

	showReq, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/v1/desktop/show", rt.Port), nil)
	if err != nil {
		return false
	}
	showReq.Header.Set("Origin", "null")
	showReq.Header.Set("X-SpinShare-Native", "1")
	showReq.Header.Set("X-SpinShare-Key", rt.ControlToken)
	showResp, err := hc.Do(showReq)
	if err != nil {
		return false
	}
	_ = showResp.Body.Close()
	return showResp.StatusCode == http.StatusAccepted || showResp.StatusCode == http.StatusOK
}

// Ensure unused installer import stays wired for type clarity.
var _ = installer.MaxActiveJobs
