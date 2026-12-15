package data

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

const (
	// DefaultTTL controls how often an existing local cache is checked in the background.
	DefaultTTL = 6 * time.Hour

	dataSchema               = "lmfpd-data-v1"
	detectorSchema           = "shared-detector-v2"
	detectorFile             = "shared_detector.bin"
	noSDKRefreshTTL          = 100 * 365 * 24 * time.Hour
	defaultCheckTimeout      = 15 * time.Second
	backgroundRefreshTimeout = 60 * time.Second
	maxHeaderBytes           = 16 * 1024 * 1024
	replaceRetryAttempts     = 3
	replaceRetryDelay        = 20 * time.Millisecond
)

var errNilManager = errors.New("data: nil manager")

// DefaultCachePath mirrors lmfpd's default cache location so modelfp and dubias
// share <OS cache>/lmfpd/data.bin seamlessly.
func DefaultCachePath() string {
	home, _ := os.UserHomeDir()
	root := os.Getenv("XDG_CACHE_HOME")
	if root == "" {
		switch runtime.GOOS {
		case "darwin":
			root = filepath.Join(home, "Library", "Caches")
		case "windows":
			if root = os.Getenv("LOCALAPPDATA"); root == "" {
				root = filepath.Join(home, "AppData", "Local")
			}
		default:
			root = filepath.Join(home, ".cache")
		}
	}
	return filepath.Join(root, "lmfpd", "data.bin")
}

// Manager loads fingerprint detector data and coordinates tracked background refreshes
// as well as synchronous update checks and forced syncs.
type Manager struct {
	Sources     []string      // defaults to lmfpd.DefaultDataURLs
	CachePath   string        // defaults to DefaultCachePath()
	DataDir     string        // optional local directory (offline mode, bypasses cache & network)
	TTL         time.Duration // defaults to DefaultTTL (6h)
	HTTPClient  *http.Client  // defaults to &http.Client{Timeout: 15 * time.Second} for bundle checks
	mu          sync.Mutex
	refreshDone chan struct{}
}

// UpdateResult reports the outcome of CheckUpdate or ForceUpdate.
type UpdateResult struct {
	Updated    bool
	OldBuiltAt string
	NewBuiltAt string
	OldSHA256  string
	NewSHA256  string
	Source     string
}

type bundleMeta struct {
	BuiltAt        string `json:"built_at"`
	Schema         any    `json:"schema"`
	DetectorSchema any    `json:"detector_schema"`
	Files          map[string]struct {
		Parts  []string `json:"parts"`
		SHA256 string   `json:"sha256"`
	} `json:"files"`
}

// NewManager creates a Manager configured with default sources, shared cache path, and 6h TTL.
func NewManager(dataDir string) *Manager {
	sources := make([]string, len(lmfpd.DefaultDataURLs))
	copy(sources, lmfpd.DefaultDataURLs)
	return &Manager{
		Sources:   sources,
		CachePath: DefaultCachePath(),
		DataDir:   dataDir,
		TTL:       DefaultTTL,
	}
}

// CachedBuiltAt quickly reads built_at from the local cache header without decoding the detector binary.
// Returns "" if the cache is missing or unreadable.
func (m *Manager) CachedBuiltAt() string {
	if m == nil {
		return ""
	}
	builtAt, _, ok := readCacheHeader(m.effectiveCachePath())
	if !ok {
		return ""
	}
	return builtAt
}

// Load returns a ready Detector. When DataDir is set it loads offline from that directory.
// Otherwise it serves from the local cache immediately and launches a tracked background refresh
// if the cache file is older than TTL; if no valid cache exists it downloads synchronously.
func (m *Manager) Load(ctx context.Context) (*lmfpd.Detector, error) {
	if m == nil {
		return nil, errNilManager
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if m.DataDir != "" {
		return lmfpd.Load(ctx, lmfpd.LoadOptions{Sources: []string{m.DataDir}})
	}

	sources := m.effectiveSources()
	if len(sources) == 0 {
		return nil, errors.New("data: no valid sources configured")
	}
	cachePath := m.effectiveCachePath()
	ttl := m.effectiveTTL()

	if _, _, ok := readCacheHeader(cachePath); !ok {
		_ = os.Remove(cachePath)
		return lmfpd.Load(ctx, lmfpd.LoadOptions{
			Sources: sources,
			Cache:   cachePath,
		})
	}

	det, err := lmfpd.Load(ctx, lmfpd.LoadOptions{
		Sources: sources,
		Cache:   cachePath,
		TTL:     noSDKRefreshTTL,
	})
	if err != nil {
		return nil, err
	}

	if info, statErr := os.Stat(cachePath); statErr == nil && time.Since(info.ModTime()) >= ttl {
		m.startBackgroundRefresh()
	}

	return det, nil
}

func (m *Manager) startBackgroundRefresh() {
	m.mu.Lock()
	if m.refreshDone != nil {
		m.mu.Unlock()
		return
	}
	done := make(chan struct{})
	m.refreshDone = done
	m.mu.Unlock()

	go func() {
		defer func() {
			m.mu.Lock()
			if m.refreshDone == done {
				m.refreshDone = nil
			}
			m.mu.Unlock()
			close(done)
		}()
		bgCtx, cancel := context.WithTimeout(context.Background(), backgroundRefreshTimeout)
		defer cancel()
		_, _ = m.ForceUpdate(bgCtx)
	}()
}

// WaitRefresh waits for any in-flight background refresh to finish, up to timeout.
// If no background refresh is running it returns immediately.
func (m *Manager) WaitRefresh(timeout time.Duration) {
	if m == nil {
		return
	}
	m.mu.Lock()
	done := m.refreshDone
	m.mu.Unlock()
	if done == nil {
		return
	}
	if timeout <= 0 {
		<-done
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
	}
}

// CheckUpdate queries remote bundle.json metadata across configured sources and compares
// the remote detector SHA-256 against the local cache without downloading chunks or modifying disk.
func (m *Manager) CheckUpdate(ctx context.Context) (UpdateResult, error) {
	if m == nil {
		return UpdateResult{}, errNilManager
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sources := m.effectiveSources()
	if len(sources) == 0 {
		return UpdateResult{}, errors.New("data: no valid sources configured")
	}
	oldBuiltAt, oldSHA256, _ := readCacheHeader(m.effectiveCachePath())

	failures := make([]string, 0, len(sources))
	for _, src := range sources {
		meta, err := m.fetchRemoteBundle(ctx, src)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s (%v)", src, err))
			continue
		}
		remoteSHA := meta.Files[detectorFile].SHA256
		return UpdateResult{
			Updated:    oldSHA256 == "" || remoteSHA != oldSHA256,
			OldBuiltAt: oldBuiltAt,
			NewBuiltAt: meta.BuiltAt,
			OldSHA256:  oldSHA256,
			NewSHA256:  remoteSHA,
			Source:     src,
		}, nil
	}

	return UpdateResult{}, fmt.Errorf("data: check update failed across sources: %s", strings.Join(failures, ", "))
}

// ForceUpdate checks remote bundle.json across configured sources and, when the remote detector
// SHA-256 differs from the local cache (or no local cache exists), downloads and validates the
// new detector into a sibling temp file before atomically replacing the cache.
func (m *Manager) ForceUpdate(ctx context.Context) (UpdateResult, error) {
	if m == nil {
		return UpdateResult{}, errNilManager
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sources := m.effectiveSources()
	if len(sources) == 0 {
		return UpdateResult{}, errors.New("data: no valid sources configured")
	}
	cachePath := m.effectiveCachePath()
	oldBuiltAt, oldSHA256, _ := readCacheHeader(cachePath)

	failures := make([]string, 0, len(sources))
	for _, src := range sources {
		meta, err := m.fetchRemoteBundle(ctx, src)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s (%v)", src, err))
			continue
		}
		remoteSHA := meta.Files[detectorFile].SHA256
		if oldSHA256 != "" && remoteSHA == oldSHA256 {
			now := time.Now()
			_ = os.Chtimes(cachePath, now, now)
			return UpdateResult{
				Updated:    false,
				OldBuiltAt: oldBuiltAt,
				NewBuiltAt: meta.BuiltAt,
				OldSHA256:  oldSHA256,
				NewSHA256:  remoteSHA,
				Source:     src,
			}, nil
		}

		if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
			return UpdateResult{}, fmt.Errorf("data: create cache directory: %w", err)
		}

		tempPath := cachePath + ".refresh-" + randomHex(8)
		det, err := lmfpd.Load(ctx, lmfpd.LoadOptions{
			Sources: []string{src},
			Cache:   tempPath,
		})
		if err != nil {
			_ = os.Remove(tempPath)
			failures = append(failures, fmt.Sprintf("%s (%v)", src, err))
			continue
		}

		newBuiltAt, newSHA, ok := readCacheHeader(tempPath)
		if !ok {
			_ = os.Remove(tempPath)
			failures = append(failures, fmt.Sprintf("%s (downloaded cache unreadable)", src))
			continue
		}
		if newBuiltAt == "" {
			newBuiltAt = det.BuiltAt()
		}

		if err := replaceFile(tempPath, cachePath); err != nil {
			_ = os.Remove(tempPath)
			return UpdateResult{}, fmt.Errorf("data: replace cache %q: %w", cachePath, err)
		}

		return UpdateResult{
			Updated:    true,
			OldBuiltAt: oldBuiltAt,
			NewBuiltAt: newBuiltAt,
			OldSHA256:  oldSHA256,
			NewSHA256:  newSHA,
			Source:     src,
		}, nil
	}

	return UpdateResult{}, fmt.Errorf("data: force update failed across sources: %s", strings.Join(failures, ", "))
}

func (m *Manager) effectiveSources() []string {
	raw := m.Sources
	if len(raw) == 0 {
		raw = lmfpd.DefaultDataURLs
	}
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !strings.HasSuffix(s, "/") {
			s += "/"
		}
		out = append(out, s)
	}
	return out
}

func (m *Manager) effectiveCachePath() string {
	if m.CachePath != "" {
		return m.CachePath
	}
	return DefaultCachePath()
}

func (m *Manager) effectiveTTL() time.Duration {
	if m.TTL > 0 {
		return m.TTL
	}
	return DefaultTTL
}

func (m *Manager) httpClient() *http.Client {
	if m.HTTPClient != nil {
		return m.HTTPClient
	}
	return &http.Client{Timeout: defaultCheckTimeout}
}

func (m *Manager) fetchRemoteBundle(ctx context.Context, source string) (bundleMeta, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source+"bundle.json", nil)
	if err != nil {
		return bundleMeta{}, err
	}
	resp, err := m.httpClient().Do(req)
	if err != nil {
		return bundleMeta{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return bundleMeta{}, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxHeaderBytes))
	if err != nil {
		return bundleMeta{}, err
	}

	var meta bundleMeta
	if err := json.Unmarshal(body, &meta); err != nil {
		return bundleMeta{}, err
	}
	if meta.Schema != dataSchema || meta.DetectorSchema != detectorSchema {
		return bundleMeta{}, fmt.Errorf("unsupported schema %v/%v", meta.Schema, meta.DetectorSchema)
	}
	file, ok := meta.Files[detectorFile]
	if !ok || file.SHA256 == "" {
		return bundleMeta{}, errors.New("bundle.json missing " + detectorFile + " sha256")
	}
	return meta, nil
}

func readCacheHeader(path string) (builtAt, sha256 string, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", false
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.Size() < 4 {
		return "", "", false
	}

	var lenBuf [4]byte
	if _, err := io.ReadFull(f, lenBuf[:]); err != nil {
		return "", "", false
	}
	length := uint64(binary.LittleEndian.Uint32(lenBuf[:]))
	if length == 0 || length > maxHeaderBytes || 4+length > uint64(info.Size()) {
		return "", "", false
	}

	headerBytes := make([]byte, length)
	if _, err := io.ReadFull(f, headerBytes); err != nil {
		return "", "", false
	}

	var meta bundleMeta
	if err := json.Unmarshal(headerBytes, &meta); err != nil {
		return "", "", false
	}
	file, exists := meta.Files[detectorFile]
	if !exists {
		return "", "", false
	}
	return meta.BuiltAt, file.SHA256, true
}

func replaceFile(src, dst string) error {
	err := os.Rename(src, dst)
	if err == nil || runtime.GOOS != "windows" {
		return err
	}
	for i := 1; i < replaceRetryAttempts; i++ {
		time.Sleep(replaceRetryDelay)
		if err = os.Rename(src, dst); err == nil {
			return nil
		}
	}

	if _, statErr := os.Stat(dst); errors.Is(statErr, os.ErrNotExist) {
		return err
	}

	backup := dst + ".bak-" + randomHex(8)
	if bakErr := os.Rename(dst, backup); bakErr != nil {
		return fmt.Errorf("move existing destination aside: %w (initial rename: %v)", bakErr, err)
	}

	if renameErr := os.Rename(src, dst); renameErr != nil {
		if restoreErr := os.Rename(backup, dst); restoreErr != nil {
			return fmt.Errorf("replace destination failed: %w (rollback failed: %v)", renameErr, restoreErr)
		}
		return renameErr
	}

	_ = os.Remove(backup)
	return nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
