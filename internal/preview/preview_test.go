package preview

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/a3ho/SpinShareBrowser/internal/config"
	"golang.org/x/sys/windows"
)

func TestExtractClipGUIDAndRangeStreaming(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "State")
	gameDir := filepath.Join(root, "Game")
	customDir := filepath.Join(root, "Custom")
	streamDir := filepath.Join(gameDir, "dlc", "StreamingAssets")
	_ = os.MkdirAll(streamDir, 0o700)
	_ = os.MkdirAll(filepath.Join(gameDir, "SpinRhythm_Data"), 0o700)
	_ = os.WriteFile(filepath.Join(gameDir, "SpinRhythm.exe"), []byte("MZ"), 0o600)

	guid := "0123456789abcdef0123456789abcdef"
	oggData := append([]byte("OggS\x00\x02\x00\x00\x00\x00\x00\x00\x00\x00\x01vorbis"), bytes.Repeat([]byte("A"), 200)...)
	if err := os.WriteFile(filepath.Join(streamDir, guid+".ogg"), oggData, 0o600); err != nil {
		t.Fatal(err)
	}

	srtbPayload := `{"largeStringValuesContainer":{"values":[{"key":"SO_ClipInfo_ClipInfo_0","val":"{\"clipAssetReference\":{\"bundle\":\"DLC_01\",\"m_guid\":\"` + guid + `\"}}"}]}}`
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "spinshare_c001.srtb") {
			_, _ = w.Write([]byte(`{"largeStringValuesContainer":{"values":[{"key":"SO_ClipInfo_ClipInfo_0","val":"{\"clipAssetReference\":{\"bundle\":\"CUSTOM\",\"m_guid\":\"` + guid + `\"}}"}]}}`))
			return
		}
		_, _ = w.Write([]byte(srtbPayload))
	}))
	defer cdn.Close()

	cfgStore, err := config.NewStore(stateDir, "", customDir)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(cfgStore, Options{
		SRTBURLFmt: cdn.URL + "/uploads/srtb/%s.srtb",
		GameRoots:  []string{gameDir},
	})

	// CUSTOM bundle must be skipped as preview_unavailable.
	if _, err := svc.Resolve(context.Background(), "spinshare_c001", ""); ErrorCode(err) != "preview_unavailable" {
		t.Fatalf("expected preview_unavailable for CUSTOM bundle, got %v", err)
	}

	// Valid DLC OGG resolves to random token URL.
	res, err := svc.Resolve(context.Background(), "spinshare_abcd", strings.Repeat("f", 32))
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if !strings.HasPrefix(res.URL, MediaPrefix) || len(res.Token) != 48 {
		t.Fatalf("unexpected resolve result: %+v", res)
	}

	// Verify HTTP Range request works cleanly!
	req := httptest.NewRequest(http.MethodGet, res.URL, nil)
	req.Header.Set("Range", "bytes=0-15")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content, got %d", rec.Code)
	}
	if rec.Header().Get("Content-Type") != "audio/ogg" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected headers: %+v", rec.Header())
	}
	if rec.Body.Len() != 16 || !bytes.Equal(rec.Body.Bytes(), oggData[:16]) {
		t.Fatalf("unexpected ranged body bytes")
	}
}

func TestVDFAndACFParsing(t *testing.T) {
	dir := t.TempDir()
	vdf := filepath.Join(dir, "libraryfolders.vdf")
	_ = os.WriteFile(vdf, []byte("\"libraryfolders\"\n{\n\t\"0\"\n\t{\n\t\t\"path\"\t\t\"D:\\\\SteamLibrary\"\n\t}\n}\n"), 0o600)
	libs := parseLibraryFoldersVDF(vdf)
	if len(libs) != 1 || libs[0] != `D:\SteamLibrary` {
		t.Fatalf("unexpected VDF libs: %+v", libs)
	}

	acf := filepath.Join(dir, "appmanifest_1058830.acf")
	_ = os.WriteFile(acf, []byte("\"AppState\"\n{\n\t\"appid\"\t\t\"1058830\"\n\t\"installdir\"\t\t\"SpinRhythm\"\n}\n"), 0o600)
	installDir, ok := parseAppManifestACF(acf)
	if !ok || installDir != "SpinRhythm" {
		t.Fatalf("unexpected ACF result: %q ok=%v", installDir, ok)
	}

	// Verify legacy numeric key VDF format ("1" "D:\\Games") + ignore app-size numeric keys ("1058830" "12345"),
	// AND verify hard-linked VDF open for write by another process (Steam running!) is readable.
	legacyVDF := filepath.Join(dir, "legacy.vdf")
	legacyLink := filepath.Join(dir, "legacy_hardlink.vdf")
	_ = os.WriteFile(legacyVDF, []byte("\"LibraryFolders\"\n{\n\t\"1\"\t\t\"E:\\\\SteamLib\"\n\t\"1058830\"\t\t\"987654\"\n}\n"), 0o600)
	if err := os.Link(legacyVDF, legacyLink); err != nil {
		t.Fatal(err)
	}
	pUTF16, _ := windows.UTF16PtrFromString(legacyLink)
	h, err := windows.CreateFile(
		pUTF16,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	legacyLibs := parseLibraryFoldersVDF(legacyLink)
	if len(legacyLibs) != 1 || legacyLibs[0] != `E:\SteamLib` {
		t.Fatalf("expected hard-linked shared legacy VDF to parse E:\\SteamLib only, got %+v", legacyLibs)
	}
}

func TestPreviewErrorCodePrefixOpenRange2MiBCapAndExiting503(t *testing.T) {
	pe := &PreviewError{Code: "game_audio_not_found", Message: "not found"}
	if got := pe.Error(); got != "game_audio_not_found: not found" {
		t.Fatalf("PreviewError.Error() = %q", got)
	}

	root := t.TempDir()
	stateDir := filepath.Join(root, "State")
	gameDir := filepath.Join(root, "Game")
	customDir := filepath.Join(root, "Custom")
	streamDir := filepath.Join(gameDir, "SpinRhythm_Data", "StreamingAssets")
	_ = os.MkdirAll(streamDir, 0o700)
	_ = os.WriteFile(filepath.Join(gameDir, "SpinRhythm.exe"), []byte("MZ"), 0o600)

	guid := "abcdef0123456789abcdef0123456789"
	const totalSize = 5 * 1024 * 1024 // 5 MiB OGG
	oggData := make([]byte, totalSize)
	copy(oggData, []byte("OggS\x00\x02\x00\x00\x00\x00\x00\x00\x00\x00\x01vorbis"))
	for i := 64; i < len(oggData); i++ {
		oggData[i] = byte(i % 251)
	}
	oggPath := filepath.Join(streamDir, guid+".ogg")
	if err := os.WriteFile(oggPath, oggData, 0o600); err != nil {
		t.Fatal(err)
	}

	srtbPayload := `{"largeStringValuesContainer":{"values":[{"key":"SO_ClipInfo_ClipInfo_0","val":"{\"clipAssetReference\":{\"bundle\":\"BASE\",\"m_guid\":\"` + guid + `\"}}"}]}}`
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(srtbPayload))
	}))
	defer cdn.Close()

	cfgStore, err := config.NewStore(stateDir, "", customDir)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(cfgStore, Options{
		SRTBURLFmt: cdn.URL + "/uploads/srtb/%s.srtb",
		GameRoots:  []string{gameDir},
	})

	res, err := svc.Resolve(context.Background(), "spinshare_5000", strings.Repeat("1", 32))
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}

	// Open-ended Range: bytes=0- must be truncated to 2 MiB (2097152 bytes) with 206 Partial Content!
	req := httptest.NewRequest(http.MethodGet, res.URL, nil)
	req.Header.Set("Range", "bytes=0-")
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("expected 206, got %d", rec.Code)
	}
	wantCR := fmt.Sprintf("bytes 0-%d/%d", MaxOpenRangeChunkBytes-1, totalSize)
	if got := rec.Header().Get("Content-Range"); got != wantCR {
		t.Fatalf("Content-Range = %q, want %q", got, wantCR)
	}
	if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(MaxOpenRangeChunkBytes) {
		t.Fatalf("Content-Length = %q, want %d", got, MaxOpenRangeChunkBytes)
	}
	if rec.Body.Len() != MaxOpenRangeChunkBytes || !bytes.Equal(rec.Body.Bytes(), oggData[:MaxOpenRangeChunkBytes]) {
		t.Fatalf("unexpected first 2MiB chunk length=%d", rec.Body.Len())
	}

	// Final open-ended chunk (4 MiB -> end) returns exact remaining 1 MiB.
	tailStart := 4 * 1024 * 1024
	req2 := httptest.NewRequest(http.MethodGet, res.URL, nil)
	req2.Header.Set("Range", fmt.Sprintf("bytes=%d-", tailStart))
	rec2 := httptest.NewRecorder()
	svc.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusPartialContent || rec2.Body.Len() != 1024*1024 || !bytes.Equal(rec2.Body.Bytes(), oggData[tailStart:]) {
		t.Fatalf("unexpected tail chunk: code=%d len=%d", rec2.Code, rec2.Body.Len())
	}

	// HEAD with open-ended Range returns 206 + headers with empty body.
	reqHead := httptest.NewRequest(http.MethodHead, res.URL, nil)
	reqHead.Header.Set("Range", "bytes=0-")
	recHead := httptest.NewRecorder()
	svc.ServeHTTP(recHead, reqHead)
	if recHead.Code != http.StatusPartialContent || recHead.Body.Len() != 0 || recHead.Header().Get("Content-Length") != strconv.Itoa(MaxOpenRangeChunkBytes) {
		t.Fatalf("unexpected HEAD open-range response: code=%d len=%d cl=%q", recHead.Code, recHead.Body.Len(), recHead.Header().Get("Content-Length"))
	}

	// Out-of-bounds open-ended Range returns 416.
	req416 := httptest.NewRequest(http.MethodGet, res.URL, nil)
	req416.Header.Set("Range", fmt.Sprintf("bytes=%d-", totalSize))
	rec416 := httptest.NewRecorder()
	svc.ServeHTTP(rec416, req416)
	if rec416.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("expected 416, got %d", rec416.Code)
	}

	// Overwriting same cacheKey after file changes must immediately evict the old token!
	oggData[100] ^= 0xFF
	_ = os.WriteFile(oggPath, append(oggData, 0x01), 0o600)
	res2, err := svc.Resolve(context.Background(), "spinshare_5000", strings.Repeat("1", 32))
	if err != nil || res2.Token == res.Token {
		t.Fatalf("expected fresh token after file change: old=%s new=%s err=%v", res.Token, res2.Token, err)
	}
	svc.mu.RLock()
	_, oldStillPresent := svc.byToken[res.Token]
	svc.mu.RUnlock()
	if oldStillPresent {
		t.Fatal("expected old token for overwritten cacheKey to be cleaned up immediately")
	}

	// SetExiting must cause ServeHTTP to return 503 Service Unavailable!
	svc.SetExiting()
	reqExit := httptest.NewRequest(http.MethodGet, res2.URL, nil)
	recExit := httptest.NewRecorder()
	svc.ServeHTTP(recExit, reqExit)
	if recExit.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 after SetExiting, got %d", recExit.Code)
	}
}
