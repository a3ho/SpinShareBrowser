package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/a3ho/SpinShareBrowser/internal/config"
	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"github.com/a3ho/SpinShareBrowser/internal/version"
	"github.com/a3ho/SpinShareBrowser/internal/winutil"
)

const (
	MaxSRTBBytes           = 32 * 1024 * 1024
	MaxAudioBytes          = 256 * 1024 * 1024
	MaxOpenRangeChunkBytes = 2 * 1024 * 1024
	MinAudioBytes          = 58
	LookupTimeout          = 12 * time.Second
	MaxCachedTokens        = 32
	TokenTTL               = 6 * time.Hour
	MaxResolvers           = 2
	MaxStreams             = 4
	DefaultSRTBURLFmt      = "https://spinshare.b-cdn.net/uploads/srtb/%s.srtb"
	MediaPrefix            = "/media/preview/"
)

var (
	reRef      = regexp.MustCompile(`(?i)^spinshare_[a-f0-9]{1,64}$`)
	reHash     = regexp.MustCompile(`(?i)^[a-f0-9]{32}$`)
	reGUID     = regexp.MustCompile(`(?i)^[a-f0-9]{32}$`)
	reTokenHex = regexp.MustCompile(`^[a-f0-9]{48}$`)
)

// PreviewError carries the exact frontend-mapped error code.
type PreviewError struct {
	Code    string
	Message string
	Cause   error
}

func (e *PreviewError) Error() string {
	if e.Code != "" && e.Message != "" {
		return e.Code + ": " + e.Message
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}
func (e *PreviewError) Unwrap() error { return e.Cause }

func ErrorCode(err error) string {
	var pe *PreviewError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

type fileSig struct {
	Dev     uint64
	Ino     uint64
	Size    int64
	MtimeNS int64
}

type cachedEntry struct {
	token      string
	path       string
	sig        fileSig
	expiresAt  time.Time
	cacheKey   string
}

// ResolveResult is returned to the frontend when local game audio is located.
type ResolveResult struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

// Options allows test overrides for SRTB CDN URL, HTTP client, and game roots.
type Options struct {
	SRTBURLFmt string
	HTTPClient *http.Client
	GameRoots  []string // optional override for testing without Steam
}

// Service resolves static CDN SRTB GUIDs to read-only local Steam OGG files and streams
// them via http.Handler with native HTTP Range support under /media/preview/<token>.
type Service struct {
	cfg        *config.Store
	srtbURLFmt string
	httpClient *http.Client
	gameRoots  []string

	resolveSem chan struct{}
	streamSem  chan struct{}

	mu         sync.RWMutex
	exiting    bool
	byToken    map[string]*cachedEntry
	byKey      map[string]string // cacheKey -> token
	tokenOrder []string
}

// NewService constructs a read-only local audio preview service.
func NewService(cfg *config.Store, opts Options) *Service {
	urlFmt := opts.SRTBURLFmt
	if urlFmt == "" {
		urlFmt = DefaultSRTBURLFmt
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{
			Timeout:   LookupTimeout,
			Transport: winutil.NewHTTPTransport(nil),
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &Service{
		cfg:        cfg,
		srtbURLFmt: urlFmt,
		httpClient: hc,
		gameRoots:  opts.GameRoots,
		resolveSem: make(chan struct{}, MaxResolvers),
		streamSem:  make(chan struct{}, MaxStreams),
		byToken:    make(map[string]*cachedEntry),
		byKey:      make(map[string]string),
	}
}

// SetExiting blocks new resolutions during shutdown.
func (s *Service) SetExiting() {
	s.mu.Lock()
	s.exiting = true
	s.mu.Unlock()
}

// Resolve locates a chart's base-game or Steam DLC OGG audio read-only and returns a
// short-lived random token URL (/media/preview/<48-hex>). Never exposes filesystem paths.
func (s *Service) Resolve(ctx context.Context, fileReference, updateHash string) (ResolveResult, error) {
	if !reRef.MatchString(fileReference) {
		return ResolveResult{}, &PreviewError{Code: "invalid_preview_reference", Message: "invalid fileReference"}
	}
	if updateHash != "" && !reHash.MatchString(updateHash) {
		return ResolveResult{}, &PreviewError{Code: "invalid_preview_reference", Message: "invalid updateHash"}
	}
	ref := strings.ToLower(fileReference)
	hash := strings.ToLower(updateHash)
	rev := s.cfg.Revision()
	var cacheKey string
	if hash != "" {
		cacheKey = ref + "|" + hash + "|" + rev
	}

	var candToken, candPath string
	var candSig fileSig
	var candHit bool
	s.mu.RLock()
	if s.exiting {
		s.mu.RUnlock()
		return ResolveResult{}, &PreviewError{Code: "shutting_down", Message: "application is exiting"}
	}
	if cacheKey != "" {
		if tok, ok := s.byKey[cacheKey]; ok {
			if entry := s.byToken[tok]; entry != nil && time.Now().Before(entry.expiresAt) {
				candToken = tok
				candPath = entry.path
				candSig = entry.sig
				candHit = true
			}
		}
	}
	s.mu.RUnlock()

	if candHit {
		if sig, err := inspectValidOgg(candPath); err == nil && sig == candSig {
			s.mu.Lock()
			if s.exiting {
				s.mu.Unlock()
				return ResolveResult{}, &PreviewError{Code: "shutting_down", Message: "application is exiting"}
			}
			if _, ok := s.byToken[candToken]; ok {
				s.touchTokenLocked(candToken)
			}
			s.mu.Unlock()
			return ResolveResult{URL: MediaPrefix + candToken, Token: candToken}, nil
		}
	}

	select {
	case s.resolveSem <- struct{}{}:
		defer func() { <-s.resolveSem }()
	case <-ctx.Done():
		return ResolveResult{}, &PreviewError{Code: "preview_lookup_failed", Message: "preview lookup cancelled", Cause: ctx.Err()}
	}

	// Fetch static CDN SRTB (no redirects, 12s deadline, 32 MiB max).
	guid, err := s.fetchSRTBGuid(ctx, ref)
	if err != nil {
		return ResolveResult{}, err
	}

	// Locate game OGG across candidate Steam roots (base + DLC).
	roots := s.gameRoots
	if len(roots) == 0 {
		roots = DiscoverGameRoots(s.cfg.TargetDir())
	}
	oggPath, sig, err := locateGameOgg(roots, guid)
	if err != nil {
		return ResolveResult{}, &PreviewError{Code: "game_audio_not_found", Message: "matching local game audio was not found", Cause: err}
	}

	tok, err := fsguard.RandomHex(24) // 48 lowercase hex chars
	if err != nil {
		return ResolveResult{}, &PreviewError{Code: "preview_lookup_failed", Message: err.Error(), Cause: err}
	}

	entry := &cachedEntry{
		token:     tok,
		path:      oggPath,
		sig:       sig,
		expiresAt: time.Now().Add(TokenTTL),
		cacheKey:  cacheKey,
	}

	s.mu.Lock()
	if s.exiting {
		s.mu.Unlock()
		return ResolveResult{}, &PreviewError{Code: "shutting_down", Message: "application is exiting"}
	}
	if cacheKey != "" {
		if prevTok, exists := s.byKey[cacheKey]; exists && prevTok != tok {
			s.removeTokenLocked(prevTok)
		}
		s.byKey[cacheKey] = tok
	}
	s.byToken[tok] = entry
	s.touchTokenLocked(tok)
	for len(s.tokenOrder) > MaxCachedTokens {
		oldest := s.tokenOrder[0]
		s.removeTokenLocked(oldest)
	}
	s.mu.Unlock()

	return ResolveResult{URL: MediaPrefix + tok, Token: tok}, nil
}

func (s *Service) touchTokenLocked(tok string) {
	for i, existing := range s.tokenOrder {
		if existing == tok {
			s.tokenOrder = append(s.tokenOrder[:i], s.tokenOrder[i+1:]...)
			break
		}
	}
	s.tokenOrder = append(s.tokenOrder, tok)
}

func (s *Service) removeTokenLocked(tok string) {
	for i, existing := range s.tokenOrder {
		if existing == tok {
			s.tokenOrder = append(s.tokenOrder[:i], s.tokenOrder[i+1:]...)
			break
		}
	}
	if oe, ok := s.byToken[tok]; ok {
		if oe.cacheKey != "" && s.byKey[oe.cacheKey] == tok {
			delete(s.byKey, oe.cacheKey)
		}
		delete(s.byToken, tok)
	}
}

// parseOpenEndedByteRange parses a single open-ended HTTP byte range header ("bytes=<start>-").
// Returns (start, true) if and only if the Range header is a single open-ended byte range.
func parseOpenEndedByteRange(hdr string) (int64, bool) {
	s := strings.TrimSpace(hdr)
	if !strings.HasPrefix(s, "bytes=") {
		return 0, false
	}
	spec := strings.TrimSpace(strings.TrimPrefix(s, "bytes="))
	if spec == "" || strings.ContainsRune(spec, ',') {
		return 0, false
	}
	parts := strings.Split(spec, "-")
	if len(parts) != 2 {
		return 0, false
	}
	startStr := strings.TrimSpace(parts[0])
	endStr := strings.TrimSpace(parts[1])
	if startStr == "" || endStr != "" {
		return 0, false
	}
	start, err := strconv.ParseInt(startStr, 10, 64)
	if err != nil || start < 0 {
		return 0, false
	}
	return start, true
}

// ServeHTTP serves GET/HEAD /media/preview/<48-hex-token> read-only with native HTTP Range
// support. Open-ended single ranges (Range: bytes=start-) are capped to 2 MiB per response
// to prevent Wails AssetServer from buffering up to 256 MiB OGG streams in RAM.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	exiting := s.exiting
	s.mu.RUnlock()
	if exiting {
		http.Error(w, "service shutting down", http.StatusServiceUnavailable)
		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !strings.HasPrefix(r.URL.Path, MediaPrefix) {
		http.NotFound(w, r)
		return
	}
	tok := strings.TrimPrefix(r.URL.Path, MediaPrefix)
	if !reTokenHex.MatchString(tok) {
		http.NotFound(w, r)
		return
	}

	s.mu.Lock()
	if s.exiting {
		s.mu.Unlock()
		http.Error(w, "service shutting down", http.StatusServiceUnavailable)
		return
	}
	entry := s.byToken[tok]
	if entry != nil && !time.Now().After(entry.expiresAt) {
		s.touchTokenLocked(tok)
	}
	s.mu.Unlock()
	if entry == nil || time.Now().After(entry.expiresAt) {
		http.NotFound(w, r)
		return
	}

	select {
	case s.streamSem <- struct{}{}:
		defer func() { <-s.streamSem }()
	default:
		http.Error(w, "too many concurrent streams", http.StatusTooManyRequests)
		return
	}

	f, info, err := fsguard.OpenSafeRegularFile(entry.path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	sig := fileSig{
		Dev:     uint64(info.VolumeSerialNumber),
		Ino:     (uint64(info.FileIndexHigh) << 32) | uint64(info.FileIndexLow),
		Size:    (int64(info.FileSizeHigh) << 32) | int64(info.FileSizeLow),
		MtimeNS: info.LastWriteTime.Nanoseconds(),
	}
	if sig != entry.sig || sig.Size < MinAudioBytes || sig.Size > MaxAudioBytes {
		http.NotFound(w, r)
		return
	}
	var hdr [64]byte
	n, err := io.ReadFull(f, hdr[:MinAudioBytes])
	if err != nil || n < MinAudioBytes || !bytes.HasPrefix(hdr[:n], []byte("OggS")) {
		http.NotFound(w, r)
		return
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		http.Error(w, "seek error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "audio/ogg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Accept-Ranges", "bytes")

	if start, ok := parseOpenEndedByteRange(r.Header.Get("Range")); ok {
		if start >= sig.Size {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", sig.Size))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		end := start + MaxOpenRangeChunkBytes - 1
		if end >= sig.Size {
			end = sig.Size - 1
		}
		length := end - start + 1
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, sig.Size))
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
		w.WriteHeader(http.StatusPartialContent)
		if r.Method == http.MethodGet {
			if _, err := f.Seek(start, io.SeekStart); err != nil {
				return
			}
			_, _ = io.CopyN(w, f, length)
		}
		return
	}

	http.ServeContent(w, r, "preview.ogg", time.Unix(0, sig.MtimeNS), f)
}

func (s *Service) fetchSRTBGuid(ctx context.Context, ref string) (string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, LookupTimeout)
	defer cancel()
	urlStr := fmt.Sprintf(s.srtbURLFmt, ref)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, urlStr, nil)
	if err != nil {
		return "", &PreviewError{Code: "preview_lookup_failed", Message: err.Error(), Cause: err}
	}
	req.Header.Set("Accept", "application/json, application/octet-stream")
	req.Header.Set("User-Agent", version.UserAgent())

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", &PreviewError{Code: "preview_lookup_failed", Message: err.Error(), Cause: err}
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return "", &PreviewError{Code: "preview_unavailable", Message: "SRTB chart not found on CDN"}
	}
	if resp.StatusCode != http.StatusOK {
		return "", &PreviewError{Code: "preview_lookup_failed", Message: fmt.Sprintf("SRTB CDN returned HTTP %d", resp.StatusCode)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxSRTBBytes+1))
	if err != nil {
		return "", &PreviewError{Code: "preview_lookup_failed", Message: err.Error(), Cause: err}
	}
	if len(body) > MaxSRTBBytes {
		return "", &PreviewError{Code: "preview_lookup_failed", Message: "SRTB exceeds 32 MiB limit"}
	}
	return ExtractClipGUID(body)
}

// ExtractClipGUID extracts the lowercase 32-hex game audio asset GUID from an SRTB JSON blob.
// Skips CUSTOM audio bundles and invalid/missing ClipInfo_0 entries.
func ExtractClipGUID(srtbJSON []byte) (string, error) {
	var doc struct {
		Container struct {
			Values []struct {
				Key string `json:"key"`
				Val string `json:"val"`
			} `json:"values"`
		} `json:"largeStringValuesContainer"`
	}
	if err := json.Unmarshal(srtbJSON, &doc); err != nil {
		return "", &PreviewError{Code: "preview_lookup_failed", Message: "invalid SRTB JSON", Cause: err}
	}
	if doc.Container.Values == nil {
		return "", &PreviewError{Code: "preview_lookup_failed", Message: "missing largeStringValuesContainer.values"}
	}
	var matched []string
	for _, entry := range doc.Container.Values {
		if entry.Key == "SO_ClipInfo_ClipInfo_0" {
			matched = append(matched, entry.Val)
		}
	}
	if len(matched) != 1 || matched[0] == "" {
		return "", &PreviewError{Code: "preview_unavailable", Message: "no unique SO_ClipInfo_ClipInfo_0 entry"}
	}
	var clip struct {
		Ref struct {
			Bundle string `json:"bundle"`
			GUID   string `json:"m_guid"`
		} `json:"clipAssetReference"`
	}
	if err := json.Unmarshal([]byte(matched[0]), &clip); err != nil {
		return "", &PreviewError{Code: "preview_lookup_failed", Message: "corrupt ClipInfo JSON", Cause: err}
	}
	bundle := strings.TrimSpace(clip.Ref.Bundle)
	if bundle == "" || strings.EqualFold(bundle, "CUSTOM") {
		return "", &PreviewError{Code: "preview_unavailable", Message: "chart uses custom or empty audio bundle"}
	}
	if !reGUID.MatchString(clip.Ref.GUID) {
		return "", &PreviewError{Code: "preview_unavailable", Message: "invalid audio clip GUID"}
	}
	return strings.ToLower(clip.Ref.GUID), nil
}

func locateGameOgg(roots []string, guid string) (string, fileSig, error) {
	relCandidates := []string{
		filepath.Join("SpinRhythm_Data", "StreamingAssets", guid+".ogg"),
		filepath.Join("dlc", "StreamingAssets", guid+".ogg"),
	}
	for _, root := range roots {
		cleanRoot, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		resolvedRoot, err := filepath.EvalSymlinks(cleanRoot)
		if err != nil {
			continue
		}
		resolvedRoot = filepath.Clean(resolvedRoot)
		for _, rel := range relCandidates {
			candidate := filepath.Join(cleanRoot, rel)
			resolved, err := filepath.EvalSymlinks(candidate)
			if err != nil {
				continue
			}
			expected := filepath.Clean(filepath.Join(resolvedRoot, rel))
			if !strings.EqualFold(filepath.Clean(resolved), expected) {
				continue
			}
			if !fsguard.PathsOverlap(resolved, resolvedRoot) {
				continue
			}
			sig, err := inspectValidOgg(resolved)
			if err == nil {
				return resolved, sig, nil
			}
		}
	}
	return "", fileSig{}, os.ErrNotExist
}

func inspectValidOgg(path string) (fileSig, error) {
	f, info, err := fsguard.OpenSafeRegularFile(path)
	if err != nil {
		return fileSig{}, err
	}
	defer f.Close()

	size := (int64(info.FileSizeHigh) << 32) | int64(info.FileSizeLow)
	if size < MinAudioBytes || size > MaxAudioBytes {
		return fileSig{}, errors.New("ogg file size out of range")
	}
	var hdr [64]byte
	n, err := io.ReadFull(f, hdr[:MinAudioBytes])
	if err != nil {
		return fileSig{}, err
	}
	// Read up to 64 bytes if available.
	if size >= 64 {
		n2, _ := f.Read(hdr[MinAudioBytes:64])
		n += n2
	}
	slice := hdr[:n]
	if !bytes.HasPrefix(slice, []byte("OggS")) {
		return fileSig{}, errors.New("missing OggS magic")
	}
	if !bytes.Contains(slice, []byte("\x01vorbis")) && !bytes.Contains(slice, []byte("OpusHead")) {
		return fileSig{}, errors.New("missing Vorbis or Opus codec header")
	}
	return fileSig{
		Dev:     uint64(info.VolumeSerialNumber),
		Ino:     (uint64(info.FileIndexHigh) << 32) | uint64(info.FileIndexLow),
		Size:    size,
		MtimeNS: info.LastWriteTime.Nanoseconds(),
	}, nil
}
