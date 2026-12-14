package preview

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/a3ho/SpinShareBrowser/internal/config"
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
}
