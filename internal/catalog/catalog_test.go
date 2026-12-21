package catalog

import (
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/a3ho/SpinShareBrowser/internal/fsguard"
	"golang.org/x/sys/windows"
)

func setupCatalogDirs(t *testing.T) (string, string) {
	t.Helper()
	stateDir := filepath.Join(t.TempDir(), "State")
	tempDir := filepath.Join(stateDir, "Temp")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := fsguard.EnsureOwnerMarker(tempDir, "temp"); err != nil {
		t.Fatal(err)
	}
	return stateDir, tempDir
}

func TestManualGzipSyncAndCooldownBooking(t *testing.T) {
	stateDir, tempDir := setupCatalogDirs(t)
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Accept-Encoding") != "gzip" {
			t.Errorf("expected Accept-Encoding: gzip, got %q", r.Header.Get("Accept-Encoding"))
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		gz := gzip.NewWriter(w)
		_, _ = gz.Write([]byte(`{"version":1,"status":200,"data":[{"id":1,"fileReference":"spinshare_abcd","updateHash":"0123456789abcdef0123456789abcdef","title":"Test Song"}]}`))
		_ = gz.Close()
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	store := NewStore(stateDir, tempDir, Options{
		Endpoint:  srv.URL + "/api/searchCharts",
		TLSConfig: srv.Client().Transport.(*http.Transport).TLSClientConfig,
		NowFunc:   func() time.Time { return now },
	})

	res := store.SyncManual(context.Background())
	if res.Outcome != "updated" || !res.Changed || res.Status.ChartCount != 1 {
		t.Fatalf("first manual sync unexpected: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(stateDir, MetaFileName)); err != nil {
		t.Fatalf("expected charts-meta.json: %v", err)
	}
	if _, err := os.Stat(filepath.Join(stateDir, DataFileName)); err != nil {
		t.Fatalf("expected charts-data.json: %v", err)
	}

	// Second manual sync within 10 minutes must hit cooldown without touching server.
	res2 := store.SyncManual(context.Background())
	if res2.Outcome != "cooldown" || res2.Status.RetryAfterSeconds <= 0 {
		t.Fatalf("expected cooldown, got %+v", res2)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 upstream hit, got %d", hits.Load())
	}

	// Reloading in a new store must preserve cooldown across restarts.
	store2 := NewStore(stateDir, tempDir, Options{
		Endpoint:  srv.URL + "/api/searchCharts",
		TLSConfig: srv.Client().Transport.(*http.Transport).TLSClientConfig,
		NowFunc:   func() time.Time { return now.Add(2 * time.Minute) },
	})
	if err := store2.Load(); err != nil {
		t.Fatalf("store2.Load: %v", err)
	}
	if rem := store2.Status().RetryAfterSeconds; rem < 470 || rem > 481 {
		t.Fatalf("expected ~480s remaining cooldown after reload, got %d", rem)
	}
}

func TestManual403ReleasesCooldownBut429RetainsIt(t *testing.T) {
	stateDir, tempDir := setupCatalogDirs(t)
	var statusCode atomic.Int32
	statusCode.Store(http.StatusForbidden)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(statusCode.Load()))
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	store := NewStore(stateDir, tempDir, Options{
		Endpoint:  srv.URL + "/api/searchCharts",
		TLSConfig: srv.Client().Transport.(*http.Transport).TLSClientConfig,
		NowFunc:   func() time.Time { return now },
	})

	// 403 must release manual cooldown.
	r403 := store.SyncManual(context.Background())
	if r403.Outcome != "failed" || r403.ErrorCode != "charts_access_denied" {
		t.Fatalf("unexpected 403 result: %+v", r403)
	}
	if r403.Status.RetryAfterSeconds != 0 {
		t.Fatalf("expected 403 to release cooldown, got %d", r403.Status.RetryAfterSeconds)
	}

	// 429 must retain 10-minute cooldown.
	statusCode.Store(http.StatusTooManyRequests)
	r429 := store.SyncManual(context.Background())
	if r429.Outcome != "failed" || r429.ErrorCode != "charts_rate_limited" {
		t.Fatalf("unexpected 429 result: %+v", r429)
	}
	if r429.Status.RetryAfterSeconds < 599 {
		t.Fatalf("expected 429 to retain ~600s cooldown, got %d", r429.Status.RetryAfterSeconds)
	}
}

func TestLegacyMigrationAndNTPRollbackClamp(t *testing.T) {
	stateDir, tempDir := setupCatalogDirs(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	// Simulate an NTP clock rollback where lastAttemptAt is 48 hours in the future!
	futureMS := now.Add(48 * time.Hour).UnixMilli()
	fetchedMS := now.Add(-2 * time.Hour).UnixMilli()
	legacy := `{"schemaVersion":3,"lastAttemptAt":` +
		jsonNumber(futureMS) + `,"fetchedAt":` + jsonNumber(fetchedMS) +
		`,"refreshError":null,"data":[{"id":7,"fileReference":"spinshare_7777","updateHash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","title":"Old"}],"automaticFailureCount":0,"automaticLastAttemptAt":null,"automaticNextAllowedAt":null,"automaticRefreshError":null,"automaticErrorCode":null}` + "\n"
	legacyPath := filepath.Join(stateDir, LegacyCacheFileName)
	if err := os.WriteFile(legacyPath, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	store := NewStore(stateDir, tempDir, Options{NowFunc: func() time.Time { return now }})
	if err := store.Load(); err != nil {
		t.Fatalf("Load legacy: %v", err)
	}
	st := store.Status()
	if st.ChartCount != 1 {
		t.Fatalf("expected 1 migrated chart, got %d", st.ChartCount)
	}
	if st.RetryAfterSeconds > 600 {
		t.Fatalf("expected NTP rollback clamp <= 600s, got %d", st.RetryAfterSeconds)
	}
	if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Fatalf("expected legacy charts-cache.json to be removed after split migration")
	}
}

func TestAutomaticBackoffAndAfterInstallCoalescing(t *testing.T) {
	stateDir, tempDir := setupCatalogDirs(t)
	var code atomic.Int32
	code.Store(http.StatusInternalServerError)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if code.Load() == http.StatusOK {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"version":1,"status":200,"data":[{"id":2,"fileReference":"spinshare_2222","updateHash":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","title":"Two"}]}`))
			return
		}
		w.WriteHeader(int(code.Load()))
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	store := NewStore(stateDir, tempDir, Options{
		Endpoint:  srv.URL + "/api/searchCharts",
		TLSConfig: srv.Client().Transport.(*http.Transport).TLSClientConfig,
		NowFunc:   func() time.Time { return now },
	})

	// First automatic failure -> 5m backoff, manual cooldown untouched.
	r1 := store.SyncAutomatic(context.Background(), false)
	if r1.Outcome != "failed" || r1.Status.AutomaticFailureCount != 1 || r1.Status.RetryAfterSeconds != 0 {
		t.Fatalf("unexpected auto failure 1: %+v", r1)
	}
	if r1.Status.AutomaticRetryAfterSeconds < 299 || r1.Status.AutomaticRetryAfterSeconds > 300 {
		t.Fatalf("expected 300s backoff, got %d", r1.Status.AutomaticRetryAfterSeconds)
	}

	// Succeed after 6 minutes.
	now = now.Add(6 * time.Minute)
	code.Store(http.StatusOK)
	r2 := store.SyncAutomatic(context.Background(), false)
	if r2.Outcome != "updated" || r2.Status.AutomaticFailureCount != 0 {
		t.Fatalf("unexpected auto success: %+v", r2)
	}

	// afterInstall 2 minutes after fetch must coalesce behind fetchedAt + 10m (~8m remaining).
	now = now.Add(2 * time.Minute)
	r3 := store.SyncAutomatic(context.Background(), true)
	if r3.Outcome != "backoff" || r3.Status.AutomaticRetryAfterSeconds < 470 || r3.Status.AutomaticRetryAfterSeconds > 481 {
		t.Fatalf("expected afterInstall coalesced backoff ~480s, got %+v", r3)
	}
}

func jsonNumber(n int64) string {
	return time.Unix(0, 0).Format("") + func() string {
		var buf [32]byte
		i := len(buf)
		neg := n < 0
		if neg {
			n = -n
		}
		if n == 0 {
			return "0"
		}
		for n > 0 {
			i--
			buf[i] = byte('0' + n%10)
			n /= 10
		}
		if neg {
			i--
			buf[i] = '-'
		}
		return string(buf[i:])
	}()
}

func TestCacheCorruptionSelfHealingAndLockPreservation(t *testing.T) {
	stateDir, tempDir := setupCatalogDirs(t)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":1,"status":200,"data":[{"id":10,"fileReference":"spinshare_1010","updateHash":"0123456789abcdef0123456789abcdef","title":"Healed"}]}`))
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	opts := Options{
		Endpoint:  srv.URL + "/api/searchCharts",
		TLSConfig: srv.Client().Transport.(*http.Transport).TLSClientConfig,
		NowFunc:   func() time.Time { return now },
	}

	// 1. Valid charts-meta.json (with active cooldown) + missing charts-data.json:
	//    Load must self-heal (FetchedAt=nil, loaded=true) while preserving cooldown!
	lastAttempt := now.Add(-2 * time.Minute).UnixMilli()
	fetched := lastAttempt
	validMeta := Meta{SchemaVersion: MetaSchemaVersion, LastAttemptAt: &lastAttempt, FetchedAt: &fetched}
	rawMeta, _ := fsguard.MarshalCompactJSON(validMeta)
	_ = os.WriteFile(filepath.Join(stateDir, MetaFileName), rawMeta, 0o600)

	store := NewStore(stateDir, tempDir, opts)
	if err := store.Load(); err != nil {
		t.Fatalf("Load with missing data should self-heal, got %v", err)
	}
	st := store.Status()
	if st.HasData || !st.Stale || st.RetryAfterSeconds < 470 {
		t.Fatalf("expected HasData=false, Stale=true, preserved ~480s cooldown, got %+v", st)
	}
	if r := store.SyncManual(context.Background()); r.Outcome != "cooldown" {
		t.Fatalf("expected cooldown preserved before expiry, got %+v", r)
	}
	// Advance past cooldown -> SyncManual heals cleanly.
	now = now.Add(9 * time.Minute)
	if r := store.SyncManual(context.Background()); r.Outcome != "updated" || r.Status.ChartCount != 1 {
		t.Fatalf("expected self-heal sync after cooldown, got %+v", r)
	}

	// 2. Corrupt charts-data.json while meta is valid: same cooldown-preserving self-heal.
	_ = os.WriteFile(filepath.Join(stateDir, DataFileName), []byte("{corrupt"), 0o600)
	store2 := NewStore(stateDir, tempDir, opts)
	if err := store2.Load(); err != nil {
		t.Fatalf("Load with corrupt data should self-heal, got %v", err)
	}
	if store2.Status().HasData || store2.Status().RetryAfterSeconds < 590 {
		t.Fatalf("expected corrupt data reset with cooldown preserved, got %+v", store2.Status())
	}

	// 3. Corrupt charts-meta.json: Load resets corrupt meta and allows immediate SyncManual rebuild!
	_ = os.WriteFile(filepath.Join(stateDir, MetaFileName), []byte("{bad-meta-json"), 0o600)
	store3 := NewStore(stateDir, tempDir, opts)
	if err := store3.Load(); err != nil {
		t.Fatalf("Load with corrupt meta should reset instead of bricking, got %v", err)
	}
	if r := store3.SyncManual(context.Background()); r.Outcome != "updated" || r.Status.ChartCount != 1 {
		t.Fatalf("expected manual sync rebuild after corrupt meta, got %+v", r)
	}

	// 4. Locked charts-data.json (sharing violation) must return charts_cache_error and NOT clear meta.
	dataPath := filepath.Join(stateDir, DataFileName)
	pUTF16, _ := windows.UTF16PtrFromString(dataPath)
	h, err := windows.CreateFile(pUTF16, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	store4 := NewStore(stateDir, tempDir, opts)
	loadErr := store4.Load()
	_ = windows.CloseHandle(h)
	if loadErr == nil || !strings.Contains(loadErr.Error(), "charts_cache_error") {
		t.Fatalf("expected charts_cache_error on locked data file, got %v", loadErr)
	}
}

func TestTolerantChartSummaryFutureFetchedAtCancelAndUTF8Truncate(t *testing.T) {
	// Tolerant PHP field decoding + skipping single bad element in array.
	raw := []byte(`[
		{"id":"42","fileReference":"spinshare_42","updateHash":false,"title":1984},
		null,
		123,
		{"id":99,"fileReference":"spinshare_99","updateHash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","title":"Valid"}
	]`)
	sums, count, err := parseChartArray(raw)
	if err != nil || count != 2 || len(sums) != 2 {
		t.Fatalf("parseChartArray tolerant decode failed: count=%d len=%d err=%v", count, len(sums), err)
	}
	if sums["spinshare_42"].ID != 42 || sums["spinshare_42"].Title != "1984" || sums["spinshare_42"].UpdateHash != "" {
		t.Fatalf("unexpected tolerant summary: %+v", sums["spinshare_42"])
	}

	// Future FetchedAt (> nowMS) must be clamped to nowMS on load.
	stateDir, tempDir := setupCatalogDirs(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	futureMS := now.Add(48 * time.Hour).UnixMilli()
	metaBytes, _ := fsguard.MarshalCompactJSON(Meta{SchemaVersion: MetaSchemaVersion, FetchedAt: &futureMS})
	_ = os.WriteFile(filepath.Join(stateDir, MetaFileName), metaBytes, 0o600)
	_ = os.WriteFile(filepath.Join(stateDir, DataFileName), []byte(`[{"id":1,"fileReference":"spinshare_1","updateHash":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","title":"T"}]`), 0o600)

	store := NewStore(stateDir, tempDir, Options{NowFunc: func() time.Time { return now }})
	if err := store.Load(); err != nil {
		t.Fatal(err)
	}
	if got := store.Status().FetchedAt; got == nil || *got != now.UnixMilli() {
		t.Fatalf("expected future FetchedAt clamped to %d, got %v", now.UnixMilli(), got)
	}

	// UTF-8 rune-boundary truncation must never split multi-byte characters.
	zh := strings.Repeat("谱", 250) // 750 bytes
	trunc := truncateErr(zh)
	if len(trunc) > 500 || !utf8.ValidString(trunc) || len(trunc) < 495 {
		t.Fatalf("truncateErr invalid UTF-8 or bad length: len=%d valid=%v", len(trunc), utf8.ValidString(trunc))
	}

	// Context cancellation during exchangeCharts must abort promptly via context.AfterFunc.
	blockCh := make(chan struct{})
	hangSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-blockCh
	}))
	defer hangSrv.Close()
	defer close(blockCh)

	sd2, td2 := setupCatalogDirs(t)
	storeCancel := NewStore(sd2, td2, Options{
		Endpoint:  hangSrv.URL + "/api/searchCharts",
		TLSConfig: hangSrv.Client().Transport.(*http.Transport).TLSClientConfig,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	res := storeCancel.SyncManual(ctx)
	elapsed := time.Since(start)
	if res.Outcome != "failed" || elapsed > 3*time.Second {
		t.Fatalf("expected prompt cancel (<3s), got outcome=%s elapsed=%v", res.Outcome, elapsed)
	}
}
