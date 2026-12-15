package data

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

type testFixture struct {
	builtAt       string
	sha256        string
	bankBytes     []byte
	bundleBytes   []byte
	detectorBytes []byte
	chunkName     string
	chunkBytes    []byte
}

func buildTestFixture(t *testing.T, builtAt string) testFixture {
	t.Helper()

	type bankModel struct {
		ID            string  `json:"id"`
		DisplayName   string  `json:"display_name"`
		Family        string  `json:"family"`
		FamilyName    string  `json:"family_name"`
		ResponseCount float64 `json:"response_count"`
	}

	models := []bankModel{{
		ID:            "test-model-a",
		DisplayName:   "Test Model A",
		Family:        "test",
		FamilyName:    "Test Family",
		ResponseCount: 12,
	}}

	bankPayload := map[string]any{
		"built_at": builtAt,
		"models":   models,
	}
	bankBytes, err := json.Marshal(bankPayload)
	if err != nil {
		t.Fatalf("marshal bank: %v", err)
	}

	// Build minimal shared_detector.bin matching lmfpd/codec.go decodeDetector.
	headerPayload := map[string]any{
		"schema":                  "shared-detector-v2",
		"base_sha256":             "base-" + builtAt,
		"source_reference_sha256": "ref-" + builtAt,
		"bank_built_at":           builtAt,
		"model_ids":               []string{"test-model-a"},
		"response_counts":         map[string]any{"$f32": 0, "n": 1},
		"ranker": map[string]any{
			"head_params": []any{},
			"full_params": []any{},
			"lda_weights": []any{},
			"lda_bias":    []any{},
			"references":  []any{},
			"bank": map[string]any{
				"hellinger": map[string]any{
					"feature_mean":          []any{},
					"feature_scale":         []any{},
					"nuisance_basis":        []any{},
					"centroids":             []any{},
					"environment_centroids": []any{},
				},
				"ordered_blocks": map[string]any{
					"feature_mean":          []any{},
					"feature_scale":         []any{},
					"nuisance_basis":        []any{},
					"centroids":             []any{},
					"environment_centroids": []any{},
				},
			},
			"blend": map[string]any{"frequency": 0.5, "positional": 0.5},
			"positional": map[string]any{
				"params":  []any{},
				"weights": []any{},
				"bias":    []any{},
			},
		},
	}
	headerBytes, err := json.Marshal(headerPayload)
	if err != nil {
		t.Fatalf("marshal detector header: %v", err)
	}

	floats := []float32{12}
	count := len(floats)
	planes := make([]byte, 4*count)
	for i, v := range floats {
		bits := math.Float32bits(v)
		planes[i] = byte(bits)
		planes[count+i] = byte(bits >> 8)
		planes[2*count+i] = byte(bits >> 16)
		planes[3*count+i] = byte(bits >> 24)
	}

	pad := (4 - ((4 + len(headerBytes)) % 4)) % 4
	detectorBytes := make([]byte, 4+len(headerBytes)+pad+len(planes))
	binary.LittleEndian.PutUint32(detectorBytes[:4], uint32(len(headerBytes)))
	copy(detectorBytes[4:], headerBytes)
	copy(detectorBytes[4+len(headerBytes)+pad:], planes)

	sum := sha256.Sum256(detectorBytes)
	detectorSHA := hex.EncodeToString(sum[:])

	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatalf("zstd writer: %v", err)
	}
	chunkBytes := enc.EncodeAll(detectorBytes, nil)
	_ = enc.Close()

	chunkName := "shared_detector.bin.zst.part00"
	bundlePayload := map[string]any{
		"schema":          "lmfpd-data-v1",
		"detector_schema": "shared-detector-v2",
		"built_at":        builtAt,
		"models":          models,
		"files": map[string]any{
			"shared_detector.bin": map[string]any{
				"parts":  []string{chunkName},
				"sha256": detectorSHA,
			},
		},
	}
	bundleBytes, err := json.Marshal(bundlePayload)
	if err != nil {
		t.Fatalf("marshal bundle: %v", err)
	}

	return testFixture{
		builtAt:       builtAt,
		sha256:        detectorSHA,
		bankBytes:     bankBytes,
		bundleBytes:   bundleBytes,
		detectorBytes: detectorBytes,
		chunkName:     chunkName,
		chunkBytes:    chunkBytes,
	}
}

func writeTestCache(t *testing.T, path string, fx testFixture) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir cache dir: %v", err)
	}
	buf := make([]byte, 4+len(fx.bundleBytes)+len(fx.detectorBytes))
	binary.LittleEndian.PutUint32(buf[:4], uint32(len(fx.bundleBytes)))
	copy(buf[4:], fx.bundleBytes)
	copy(buf[4+len(fx.bundleBytes):], fx.detectorBytes)
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatalf("write cache: %v", err)
	}
}

func newFixtureServer(t *testing.T, fx testFixture, chunkHits *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bundle.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(fx.bundleBytes)
		case "/chunks/" + fx.chunkName:
			if chunkHits != nil {
				chunkHits.Add(1)
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(fx.chunkBytes)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestManagerLoadLocalDir(t *testing.T) {
	fx := buildTestFixture(t, "2026-12-10T00:00:00Z")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "unified_bank.json"), fx.bankBytes, 0o644); err != nil {
		t.Fatalf("write unified_bank.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "shared_detector.bin"), fx.detectorBytes, 0o644); err != nil {
		t.Fatalf("write shared_detector.bin: %v", err)
	}

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	defer srv.Close()

	mgr := NewManager(dir)
	mgr.Sources = []string{srv.URL + "/"}
	mgr.CachePath = filepath.Join(t.TempDir(), "data.bin")

	det, err := mgr.Load(context.Background())
	if err != nil {
		t.Fatalf("Load local dir failed: %v", err)
	}
	if det.BuiltAt() != fx.builtAt {
		t.Fatalf("BuiltAt() = %q, want %q", det.BuiltAt(), fx.builtAt)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP requests in local DataDir mode, got %d", hits.Load())
	}
}

func TestManagerForceUpdateNoChange(t *testing.T) {
	fx := buildTestFixture(t, "2026-12-11T00:00:00Z")
	cachePath := filepath.Join(t.TempDir(), "data.bin")
	writeTestCache(t, cachePath, fx)

	oldTime := time.Now().Add(-10 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(cachePath, oldTime, oldTime); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	var chunkHits atomic.Int32
	srv := newFixtureServer(t, fx, &chunkHits)
	defer srv.Close()

	mgr := &Manager{
		Sources:   []string{srv.URL}, // intentionally without trailing slash to test normalization
		CachePath: cachePath,
		TTL:       DefaultTTL,
	}

	res, err := mgr.ForceUpdate(context.Background())
	if err != nil {
		t.Fatalf("ForceUpdate failed: %v", err)
	}
	if res.Updated {
		t.Fatalf("expected Updated=false, got true: %+v", res)
	}
	if res.OldBuiltAt != fx.builtAt || res.NewBuiltAt != fx.builtAt {
		t.Fatalf("unexpected builtAt values: %+v", res)
	}
	if res.OldSHA256 != fx.sha256 || res.NewSHA256 != fx.sha256 {
		t.Fatalf("unexpected sha256 values: %+v", res)
	}
	if chunkHits.Load() != 0 {
		t.Fatalf("expected 0 chunk requests when unchanged, got %d", chunkHits.Load())
	}
	info, err := os.Stat(cachePath)
	if err != nil {
		t.Fatalf("stat cache: %v", err)
	}
	if !info.ModTime().After(oldTime) {
		t.Fatalf("expected cache mtime to be refreshed past %v, got %v", oldTime, info.ModTime())
	}
}

func TestManagerForceUpdateDownloadsAndReplaces(t *testing.T) {
	fxV1 := buildTestFixture(t, "2026-12-10T00:00:00Z")
	fxV2 := buildTestFixture(t, "2026-12-15T00:00:00Z")
	cachePath := filepath.Join(t.TempDir(), "data.bin")
	writeTestCache(t, cachePath, fxV1)

	var chunkHits atomic.Int32
	srv := newFixtureServer(t, fxV2, &chunkHits)
	defer srv.Close()

	mgr := &Manager{
		Sources:   []string{srv.URL + "/"},
		CachePath: cachePath,
		TTL:       DefaultTTL,
	}

	res, err := mgr.ForceUpdate(context.Background())
	if err != nil {
		t.Fatalf("ForceUpdate failed: %v", err)
	}
	if !res.Updated {
		t.Fatalf("expected Updated=true, got false: %+v", res)
	}
	if res.OldBuiltAt != fxV1.builtAt || res.NewBuiltAt != fxV2.builtAt {
		t.Fatalf("unexpected BuiltAt transition: %+v", res)
	}
	if res.OldBuiltAt == res.NewBuiltAt {
		t.Fatalf("expected OldBuiltAt != NewBuiltAt")
	}
	if res.OldSHA256 != fxV1.sha256 || res.NewSHA256 != fxV2.sha256 {
		t.Fatalf("unexpected SHA256 transition: %+v", res)
	}
	if chunkHits.Load() != 1 {
		t.Fatalf("expected 1 chunk download, got %d", chunkHits.Load())
	}

	det, err := mgr.Load(context.Background())
	if err != nil {
		t.Fatalf("subsequent Load failed: %v", err)
	}
	if det.BuiltAt() != fxV2.builtAt {
		t.Fatalf("subsequent Load BuiltAt() = %q, want %q", det.BuiltAt(), fxV2.builtAt)
	}
}

func TestManagerLoadTriggersTrackedBackgroundRefresh(t *testing.T) {
	fxV1 := buildTestFixture(t, "2026-12-10T00:00:00Z")
	fxV2 := buildTestFixture(t, "2026-12-15T12:00:00Z")
	cachePath := filepath.Join(t.TempDir(), "data.bin")
	writeTestCache(t, cachePath, fxV1)

	staleTime := time.Now().Add(-7 * time.Hour)
	if err := os.Chtimes(cachePath, staleTime, staleTime); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	var chunkHits atomic.Int32
	srv := newFixtureServer(t, fxV2, &chunkHits)
	defer srv.Close()

	mgr := &Manager{
		Sources:   []string{srv.URL + "/"},
		CachePath: cachePath,
		TTL:       DefaultTTL,
	}

	det, err := mgr.Load(context.Background())
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if det.BuiltAt() != fxV1.builtAt {
		t.Fatalf("expected immediate cached v1 BuiltAt()=%q, got %q", fxV1.builtAt, det.BuiltAt())
	}

	mgr.WaitRefresh(5 * time.Second)

	if got := mgr.CachedBuiltAt(); got != fxV2.builtAt {
		t.Fatalf("after WaitRefresh, CachedBuiltAt() = %q, want %q", got, fxV2.builtAt)
	}
	if chunkHits.Load() != 1 {
		t.Fatalf("expected 1 background chunk download, got %d", chunkHits.Load())
	}
}

func TestManagerCheckUpdateDoesNotModifyCache(t *testing.T) {
	fxV1 := buildTestFixture(t, "2026-12-10T00:00:00Z")
	fxV2 := buildTestFixture(t, "2026-12-15T18:00:00Z")
	cachePath := filepath.Join(t.TempDir(), "data.bin")
	writeTestCache(t, cachePath, fxV1)

	origBytes, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("read cache: %v", err)
	}
	origTime := time.Now().Add(-8 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(cachePath, origTime, origTime); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	var chunkHits atomic.Int32
	srv := newFixtureServer(t, fxV2, &chunkHits)
	defer srv.Close()

	mgr := &Manager{
		Sources:   []string{srv.URL + "/"},
		CachePath: cachePath,
		TTL:       DefaultTTL,
	}

	res, err := mgr.CheckUpdate(context.Background())
	if err != nil {
		t.Fatalf("CheckUpdate failed: %v", err)
	}
	if !res.Updated {
		t.Fatalf("expected Updated=true, got false: %+v", res)
	}
	if res.OldBuiltAt != fxV1.builtAt || res.NewBuiltAt != fxV2.builtAt {
		t.Fatalf("unexpected BuiltAt: %+v", res)
	}
	if res.OldSHA256 != fxV1.sha256 || res.NewSHA256 != fxV2.sha256 {
		t.Fatalf("unexpected SHA256: %+v", res)
	}
	if chunkHits.Load() != 0 {
		t.Fatalf("CheckUpdate should not download chunks, got %d requests", chunkHits.Load())
	}

	afterBytes, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("read cache after CheckUpdate: %v", err)
	}
	if string(afterBytes) != string(origBytes) {
		t.Fatalf("CheckUpdate modified disk cache contents")
	}
	info, err := os.Stat(cachePath)
	if err != nil {
		t.Fatalf("stat cache after CheckUpdate: %v", err)
	}
	if !info.ModTime().Equal(origTime) {
		t.Fatalf("CheckUpdate modified cache mtime: got %v, want %v", info.ModTime(), origTime)
	}
}

func TestManagerSourceFallback(t *testing.T) {
	fx := buildTestFixture(t, "2026-12-15T20:00:00Z")

	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream failure", http.StatusInternalServerError)
	}))
	defer badSrv.Close()

	var chunkHits atomic.Int32
	goodSrv := newFixtureServer(t, fx, &chunkHits)
	defer goodSrv.Close()

	cachePath := filepath.Join(t.TempDir(), "data.bin")
	mgr := &Manager{
		Sources:   []string{badSrv.URL + "/", goodSrv.URL + "/"},
		CachePath: cachePath,
		TTL:       DefaultTTL,
	}

	res, err := mgr.ForceUpdate(context.Background())
	if err != nil {
		t.Fatalf("ForceUpdate with fallback failed: %v", err)
	}
	if !res.Updated {
		t.Fatalf("expected Updated=true, got false")
	}
	if res.NewBuiltAt != fx.builtAt || res.Source != goodSrv.URL+"/" {
		t.Fatalf("unexpected fallback result: %+v", res)
	}
	if mgr.CachedBuiltAt() != fx.builtAt {
		t.Fatalf("CachedBuiltAt() = %q, want %q", mgr.CachedBuiltAt(), fx.builtAt)
	}
}

func TestManagerLoadMissingCacheAndDefaultCachePath(t *testing.T) {
	if got := DefaultCachePath(); !strings.HasSuffix(filepath.ToSlash(got), "/lmfpd/data.bin") {
		t.Fatalf("DefaultCachePath() = %q, expected suffix /lmfpd/data.bin", got)
	}

	fx := buildTestFixture(t, "2026-12-15T21:00:00Z")
	var chunkHits atomic.Int32
	srv := newFixtureServer(t, fx, &chunkHits)
	defer srv.Close()

	cachePath := filepath.Join(t.TempDir(), "nested", "data.bin")
	mgr := &Manager{
		Sources:   []string{srv.URL},
		CachePath: cachePath,
	}
	if got := mgr.CachedBuiltAt(); got != "" {
		t.Fatalf("expected empty CachedBuiltAt for missing cache, got %q", got)
	}

	det, err := mgr.Load(context.Background())
	if err != nil {
		t.Fatalf("Load missing cache failed: %v", err)
	}
	if det.BuiltAt() != fx.builtAt {
		t.Fatalf("BuiltAt() = %q, want %q", det.BuiltAt(), fx.builtAt)
	}
	if got := mgr.CachedBuiltAt(); got != fx.builtAt {
		t.Fatalf("CachedBuiltAt() after sync download = %q, want %q", got, fx.builtAt)
	}
	mgr.WaitRefresh(time.Second)
}

func TestManagerLoadFreshCacheSkipsNetwork(t *testing.T) {
	fx := buildTestFixture(t, "2026-12-15T22:00:00Z")
	cachePath := filepath.Join(t.TempDir(), "data.bin")
	writeTestCache(t, cachePath, fx)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "should not be hit for fresh cache", http.StatusInternalServerError)
	}))
	defer srv.Close()

	mgr := &Manager{
		Sources:   []string{srv.URL + "/"},
		CachePath: cachePath,
		TTL:       DefaultTTL,
	}

	det, err := mgr.Load(context.Background())
	if err != nil {
		t.Fatalf("Load fresh cache failed: %v", err)
	}
	if det.BuiltAt() != fx.builtAt {
		t.Fatalf("BuiltAt() = %q, want %q", det.BuiltAt(), fx.builtAt)
	}
	mgr.WaitRefresh(time.Second)
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP requests for fresh cache, got %d", hits.Load())
	}
}

func TestManagerLoadCorruptCacheRecovers(t *testing.T) {
	fx := buildTestFixture(t, "2026-12-15T23:00:00Z")
	var chunkHits atomic.Int32
	srv := newFixtureServer(t, fx, &chunkHits)
	defer srv.Close()

	t.Run("corrupt header", func(t *testing.T) {
		cachePath := filepath.Join(t.TempDir(), "data.bin")
		if err := os.WriteFile(cachePath, []byte("not-a-valid-cache"), 0o644); err != nil {
			t.Fatalf("write corrupt cache: %v", err)
		}
		mgr := &Manager{
			Sources:   []string{srv.URL + "/"},
			CachePath: cachePath,
		}
		if got := mgr.CachedBuiltAt(); got != "" {
			t.Fatalf("expected empty CachedBuiltAt on corrupt header, got %q", got)
		}
		det, err := mgr.Load(context.Background())
		if err != nil {
			t.Fatalf("Load recovery failed: %v", err)
		}
		if det.BuiltAt() != fx.builtAt {
			t.Fatalf("BuiltAt() = %q, want %q", det.BuiltAt(), fx.builtAt)
		}
		if mgr.CachedBuiltAt() != fx.builtAt {
			t.Fatalf("cache was not repaired, CachedBuiltAt() = %q", mgr.CachedBuiltAt())
		}
	})

	t.Run("valid header with corrupt detector body", func(t *testing.T) {
		cachePath := filepath.Join(t.TempDir(), "data.bin")
		buf := make([]byte, 4+len(fx.bundleBytes)+8)
		binary.LittleEndian.PutUint32(buf[:4], uint32(len(fx.bundleBytes)))
		copy(buf[4:], fx.bundleBytes)
		copy(buf[4+len(fx.bundleBytes):], []byte{0xff, 0xff, 0xff, 0xff, 0x01, 0x02, 0x03, 0x04})
		if err := os.WriteFile(cachePath, buf, 0o644); err != nil {
			t.Fatalf("write corrupt body cache: %v", err)
		}
		mgr := &Manager{
			Sources:   []string{srv.URL + "/"},
			CachePath: cachePath,
		}
		det, err := mgr.Load(context.Background())
		if err != nil {
			t.Fatalf("Load recovery from corrupt body failed: %v", err)
		}
		if det.BuiltAt() != fx.builtAt {
			t.Fatalf("BuiltAt() = %q, want %q", det.BuiltAt(), fx.builtAt)
		}
		if mgr.CachedBuiltAt() != fx.builtAt {
			t.Fatalf("cache was not repaired, CachedBuiltAt() = %q", mgr.CachedBuiltAt())
		}
	})
}

func TestManagerWaitRefreshTimeout(t *testing.T) {
	fxV1 := buildTestFixture(t, "2026-12-10T00:00:00Z")
	fxV2 := buildTestFixture(t, "2026-12-16T00:00:00Z")
	cachePath := filepath.Join(t.TempDir(), "data.bin")
	writeTestCache(t, cachePath, fxV1)

	staleTime := time.Now().Add(-7 * time.Hour)
	if err := os.Chtimes(cachePath, staleTime, staleTime); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	started := make(chan struct{})
	unblock := make(chan struct{})
	var startOnce sync.Once
	var unblockOnce sync.Once
	release := func() { unblockOnce.Do(func() { close(unblock) }) }

	var bundleHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bundle.json":
			bundleHits.Add(1)
			startOnce.Do(func() { close(started) })
			select {
			case <-unblock:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(fxV2.bundleBytes)
		case "/chunks/" + fxV2.chunkName:
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(fxV2.chunkBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	defer release()

	mgr := &Manager{
		Sources:   []string{srv.URL + "/"},
		CachePath: cachePath,
		TTL:       DefaultTTL,
	}

	det, err := mgr.Load(context.Background())
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if det.BuiltAt() != fxV1.builtAt {
		t.Fatalf("BuiltAt() = %q, want %q", det.BuiltAt(), fxV1.builtAt)
	}

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for background refresh to start")
	}

	// Second Load while refresh is in flight should coalesce instead of spawning another refresh.
	if _, err := mgr.Load(context.Background()); err != nil {
		t.Fatalf("concurrent Load failed: %v", err)
	}

	start := time.Now()
	mgr.WaitRefresh(30 * time.Millisecond)
	elapsed := time.Since(start)
	if elapsed >= 300*time.Millisecond {
		t.Fatalf("WaitRefresh(30ms) took %v, want < 300ms", elapsed)
	}
	if got := bundleHits.Load(); got != 1 {
		t.Fatalf("expected 1 coalesced bundle request while stalled, got %d", got)
	}

	release()
	mgr.WaitRefresh(5 * time.Second)

	if got := mgr.CachedBuiltAt(); got != fxV2.builtAt {
		t.Fatalf("after unblock, CachedBuiltAt() = %q, want %q", got, fxV2.builtAt)
	}

	det2, err := mgr.Load(context.Background())
	if err != nil {
		t.Fatalf("subsequent Load failed: %v", err)
	}
	if det2.BuiltAt() != fxV2.builtAt {
		t.Fatalf("subsequent Load BuiltAt() = %q, want %q", det2.BuiltAt(), fxV2.builtAt)
	}
}

func TestManagerForceUpdateChunkFailureCleansTempAndPreservesCache(t *testing.T) {
	fxV1 := buildTestFixture(t, "2026-12-10T00:00:00Z")
	fxV2 := buildTestFixture(t, "2026-12-16T06:00:00Z")
	cacheDir := t.TempDir()
	cachePath := filepath.Join(cacheDir, "data.bin")
	writeTestCache(t, cachePath, fxV1)

	origBytes, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("read original cache: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bundle.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(fxV2.bundleBytes)
		case "/chunks/" + fxV2.chunkName:
			http.Error(w, "chunk failure", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mgr := &Manager{
		Sources:   []string{srv.URL + "/"},
		CachePath: cachePath,
		TTL:       DefaultTTL,
	}

	res, err := mgr.ForceUpdate(context.Background())
	if err == nil {
		t.Fatalf("expected ForceUpdate to fail on chunk HTTP 500, got success: %+v", res)
	}
	if res.Updated {
		t.Fatalf("expected Updated=false on failure, got true")
	}

	afterBytes, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("read cache after failure: %v", err)
	}
	if !bytes.Equal(afterBytes, origBytes) {
		t.Fatalf("original cache contents were altered on failed update")
	}
	if got := mgr.CachedBuiltAt(); got != fxV1.builtAt {
		t.Fatalf("CachedBuiltAt() = %q, want %q", got, fxV1.builtAt)
	}

	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatalf("ReadDir cacheDir: %v", err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".refresh-") {
			t.Fatalf("found leftover temp file %q after failed ForceUpdate", entry.Name())
		}
	}
}

func TestNilManagerGuards(t *testing.T) {
	var mgr *Manager

	if got := mgr.CachedBuiltAt(); got != "" {
		t.Fatalf("(*Manager)(nil).CachedBuiltAt() = %q, want empty", got)
	}

	mgr.WaitRefresh(0)
	mgr.WaitRefresh(10 * time.Millisecond)

	if det, err := mgr.Load(context.Background()); err == nil || det != nil {
		t.Fatalf("(*Manager)(nil).Load() = (%v, %v), want (nil, error)", det, err)
	}
	if res, err := mgr.CheckUpdate(context.Background()); err == nil || res.Updated {
		t.Fatalf("(*Manager)(nil).CheckUpdate() = (%+v, %v), want (zero, error)", res, err)
	}
	if res, err := mgr.ForceUpdate(context.Background()); err == nil || res.Updated {
		t.Fatalf("(*Manager)(nil).ForceUpdate() = (%+v, %v), want (zero, error)", res, err)
	}
}
