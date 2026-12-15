package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultRepo is the default GitHub repository checked for releases.
	DefaultRepo = "hunxuankai/modelfp"
	// DefaultAPIBaseURL is the default GitHub REST API base URL.
	DefaultAPIBaseURL = "https://api.github.com"
	// ChecksumsAssetName is the GoReleaser checksum manifest filename.
	ChecksumsAssetName = "checksums.txt"

	updaterUserAgent    = "modelfp-updater"
	defaultHTTPTimeout  = 60 * time.Second
	maxReleaseJSONBytes = 4 << 20   // 4 MiB
	maxChecksumBytes    = 1 << 20   // 1 MiB
	maxArchiveBytes     = 100 << 20 // 100 MiB
	maxBinaryBytes      = 100 << 20 // 100 MiB
)

// ErrNoReleases is returned when the target repository has no published releases (HTTP 404).
var ErrNoReleases = errors.New("updater: no releases published")

// Options configures GitHub Release discovery and self-update behavior.
type Options struct {
	Repo           string       // defaults to DefaultRepo
	APIBaseURL     string       // defaults to DefaultAPIBaseURL (overridable in tests)
	CurrentVersion string       // e.g. "0.1.0", "v0.1.0", or "dev"
	GOOS           string       // defaults to runtime.GOOS
	GOARCH         string       // defaults to runtime.GOARCH
	HTTPClient     *http.Client // defaults to &http.Client{Timeout: 60 * time.Second}
}

func (o Options) effectiveRepo() string {
	if repo := strings.TrimSpace(o.Repo); repo != "" {
		return strings.Trim(repo, "/")
	}
	return DefaultRepo
}

func (o Options) effectiveAPIBaseURL() string {
	if base := strings.TrimSpace(o.APIBaseURL); base != "" {
		return strings.TrimRight(base, "/")
	}
	return DefaultAPIBaseURL
}

func (o Options) effectiveGOOS() string {
	if goos := strings.TrimSpace(o.GOOS); goos != "" {
		return goos
	}
	return runtime.GOOS
}

func (o Options) effectiveGOARCH() string {
	if goarch := strings.TrimSpace(o.GOARCH); goarch != "" {
		return goarch
	}
	return runtime.GOARCH
}

func (o Options) effectiveClient() *http.Client {
	if o.HTTPClient != nil {
		return o.HTTPClient
	}
	return &http.Client{Timeout: defaultHTTPTimeout}
}

// ReleaseInfo summarizes the latest GitHub Release relative to the running binary.
type ReleaseInfo struct {
	CurrentVersion string
	LatestVersion  string
	HasUpdate      bool
	AssetName      string
	AssetURL       string
	ChecksumURL    string
	ReleaseURL     string
}

type githubRelease struct {
	TagName string        `json:"tag_name"`
	HTMLURL string        `json:"html_url"`
	Assets  []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type semver struct {
	major      uint64
	minor      uint64
	patch      uint64
	prerelease string
}

// CompareSemver compares current against latest using SemVer 2.0 precedence.
// Leading "v" prefixes and surrounding whitespace are ignored.
// A current version of "dev" or "" is always considered older (-1) than any valid release semver.
func CompareSemver(current, latest string) (int, error) {
	lat, err := parseSemver(latest)
	if err != nil {
		return 0, fmt.Errorf("updater: invalid latest version %q: %w", latest, err)
	}

	curTrimmed := strings.TrimSpace(current)
	if curTrimmed == "" || curTrimmed == "dev" {
		return -1, nil
	}

	cur, err := parseSemver(curTrimmed)
	if err != nil {
		return 0, fmt.Errorf("updater: invalid current version %q: %w", current, err)
	}

	if cur.major != lat.major {
		return cmpUint64(cur.major, lat.major), nil
	}
	if cur.minor != lat.minor {
		return cmpUint64(cur.minor, lat.minor), nil
	}
	if cur.patch != lat.patch {
		return cmpUint64(cur.patch, lat.patch), nil
	}

	switch {
	case cur.prerelease == "" && lat.prerelease == "":
		return 0, nil
	case cur.prerelease != "" && lat.prerelease == "":
		return -1, nil
	case cur.prerelease == "" && lat.prerelease != "":
		return 1, nil
	default:
		return comparePrerelease(cur.prerelease, lat.prerelease), nil
	}
}

func parseSemver(raw string) (semver, error) {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if s == "" {
		return semver{}, errors.New("empty version")
	}

	coreAndPre, _, _ := strings.Cut(s, "+")
	core, pre, hasPre := strings.Cut(coreAndPre, "-")
	if hasPre && pre == "" {
		return semver{}, errors.New("empty prerelease identifier")
	}

	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return semver{}, errors.New("expected major.minor.patch")
	}

	nums := make([]uint64, 3)
	for i, p := range parts {
		if !isAllDigits(p) {
			return semver{}, fmt.Errorf("invalid numeric component %q", p)
		}
		v, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return semver{}, fmt.Errorf("invalid numeric component %q: %w", p, err)
		}
		nums[i] = v
	}

	return semver{
		major:      nums[0],
		minor:      nums[1],
		patch:      nums[2],
		prerelease: pre,
	}, nil
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func cmpUint64(a, b uint64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func comparePrerelease(a, b string) int {
	ap := strings.Split(a, ".")
	bp := strings.Split(b, ".")
	n := len(ap)
	if len(bp) < n {
		n = len(bp)
	}
	for i := 0; i < n; i++ {
		if ap[i] == bp[i] {
			continue
		}
		aNum := isAllDigits(ap[i])
		bNum := isAllDigits(bp[i])
		switch {
		case aNum && bNum:
			av, errA := strconv.ParseUint(ap[i], 10, 64)
			bv, errB := strconv.ParseUint(bp[i], 10, 64)
			if errA == nil && errB == nil {
				return cmpUint64(av, bv)
			}
			return strings.Compare(ap[i], bp[i])
		case aNum && !bNum:
			return -1
		case !aNum && bNum:
			return 1
		default:
			return strings.Compare(ap[i], bp[i])
		}
	}
	if len(ap) < len(bp) {
		return -1
	}
	if len(ap) > len(bp) {
		return 1
	}
	return 0
}

// ExpectedAssetName returns the GoReleaser archive filename for the given version and target platform.
func ExpectedAssetName(ver, goos, goarch string) string {
	cleanVer := strings.TrimPrefix(strings.TrimSpace(ver), "v")
	if goos == "windows" {
		return fmt.Sprintf("modelfp_%s_%s_%s.zip", cleanVer, goos, goarch)
	}
	return fmt.Sprintf("modelfp_%s_%s_%s.tar.gz", cleanVer, goos, goarch)
}

// CheckLatest queries the GitHub Releases API for the latest release and matches platform assets.
func CheckLatest(ctx context.Context, opts Options) (*ReleaseInfo, error) {
	repo := opts.effectiveRepo()
	apiBase := opts.effectiveAPIBaseURL()
	goos := opts.effectiveGOOS()
	goarch := opts.effectiveGOARCH()
	client := opts.effectiveClient()

	endpoint := fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("updater: build release request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", updaterUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("updater: fetch latest release: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w for %s", ErrNoReleases, repo)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("updater: GitHub API returned HTTP %d", resp.StatusCode)
	}

	body, err := readBounded(resp.Body, maxReleaseJSONBytes)
	if err != nil {
		return nil, fmt.Errorf("updater: read release response: %w", err)
	}

	var rel githubRelease
	if err := json.Unmarshal(body, &rel); err != nil {
		return nil, fmt.Errorf("updater: decode release JSON: %w", err)
	}
	if strings.TrimSpace(rel.TagName) == "" {
		return nil, errors.New("updater: release response missing tag_name")
	}

	cmp, err := CompareSemver(opts.CurrentVersion, rel.TagName)
	if err != nil {
		return nil, err
	}

	assetName := ExpectedAssetName(rel.TagName, goos, goarch)
	var assetURL, checksumURL string
	for _, a := range rel.Assets {
		switch a.Name {
		case assetName:
			assetURL = a.BrowserDownloadURL
		case ChecksumsAssetName:
			checksumURL = a.BrowserDownloadURL
		}
	}

	return &ReleaseInfo{
		CurrentVersion: opts.CurrentVersion,
		LatestVersion:  rel.TagName,
		HasUpdate:      cmp < 0,
		AssetName:      assetName,
		AssetURL:       assetURL,
		ChecksumURL:    checksumURL,
		ReleaseURL:     rel.HTMLURL,
	}, nil
}

// ParseChecksum extracts the lowercase 64-character hex SHA-256 digest for assetName
// from a GoReleaser checksums.txt file.
func ParseChecksum(checksumText, assetName string) (string, error) {
	target := strings.TrimSpace(assetName)
	if target == "" {
		return "", errors.New("updater: empty asset name")
	}

	for _, rawLine := range strings.Split(checksumText, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		sep := strings.IndexAny(line, " \t")
		if sep <= 0 {
			continue
		}
		hashPart := strings.TrimSpace(line[:sep])
		namePart := strings.TrimSpace(line[sep:])
		namePart = strings.TrimPrefix(namePart, "*")
		if namePart != target {
			continue
		}
		if len(hashPart) != 64 {
			return "", fmt.Errorf("updater: invalid SHA-256 length for %q", target)
		}
		if _, err := hex.DecodeString(hashPart); err != nil {
			return "", fmt.Errorf("updater: invalid SHA-256 hex for %q: %w", target, err)
		}
		return strings.ToLower(hashPart), nil
	}

	return "", fmt.Errorf("updater: checksum for %q not found in %s", target, ChecksumsAssetName)
}

// DownloadAndVerify fetches checksums.txt and the release archive, verifies the SHA-256 digest,
// and extracts the platform binary bytes from the archive.
func DownloadAndVerify(ctx context.Context, client *http.Client, info *ReleaseInfo, goos string) ([]byte, error) {
	if info == nil {
		return nil, errors.New("updater: nil release info")
	}
	if strings.TrimSpace(info.AssetName) == "" {
		return nil, errors.New("updater: missing asset name")
	}
	if strings.TrimSpace(info.AssetURL) == "" {
		return nil, fmt.Errorf("updater: release %s has no asset %q", info.LatestVersion, info.AssetName)
	}
	if strings.TrimSpace(info.ChecksumURL) == "" {
		return nil, fmt.Errorf("updater: release %s is missing %s", info.LatestVersion, ChecksumsAssetName)
	}
	if client == nil {
		client = &http.Client{Timeout: defaultHTTPTimeout}
	}
	if strings.TrimSpace(goos) == "" {
		goos = runtime.GOOS
	}

	checksumBytes, err := downloadBytes(ctx, client, info.ChecksumURL, maxChecksumBytes)
	if err != nil {
		return nil, fmt.Errorf("updater: download %s: %w", ChecksumsAssetName, err)
	}
	expectedHash, err := ParseChecksum(string(checksumBytes), info.AssetName)
	if err != nil {
		return nil, err
	}

	archiveBytes, err := downloadBytes(ctx, client, info.AssetURL, maxArchiveBytes)
	if err != nil {
		return nil, fmt.Errorf("updater: download %s: %w", info.AssetName, err)
	}

	sum := sha256.Sum256(archiveBytes)
	actualHash := hex.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(actualHash), []byte(expectedHash)) != 1 {
		return nil, fmt.Errorf("updater: SHA-256 mismatch for %s: got %s, want %s", info.AssetName, actualHash, expectedHash)
	}

	targetBinary := "modelfp"
	if goos == "windows" {
		targetBinary = "modelfp.exe"
	}

	if strings.HasSuffix(strings.ToLower(info.AssetName), ".zip") {
		return extractFromZip(archiveBytes, targetBinary)
	}
	return extractFromTarGz(archiveBytes, targetBinary)
}

// ApplyUpdate checks for a newer release, downloads and verifies it if available,
// and replaces execPath on disk.
func ApplyUpdate(ctx context.Context, opts Options, execPath string) (*ReleaseInfo, error) {
	info, err := CheckLatest(ctx, opts)
	if err != nil {
		return nil, err
	}
	if !info.HasUpdate {
		return info, nil
	}

	effectiveGOOS := opts.effectiveGOOS()
	binBytes, err := DownloadAndVerify(ctx, opts.effectiveClient(), info, effectiveGOOS)
	if err != nil {
		return nil, err
	}
	if err := ReplaceExecutable(execPath, binBytes, effectiveGOOS); err != nil {
		return nil, err
	}
	return info, nil
}

func downloadBytes(ctx context.Context, client *http.Client, url string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", updaterUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return readBounded(resp.Body, maxBytes)
}

func readBounded(r io.Reader, maxBytes int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("response exceeds maximum allowed size of %d bytes", maxBytes)
	}
	return data, nil
}

func isSafeArchiveEntryPath(rawName string) (string, bool) {
	s := strings.ReplaceAll(rawName, "\\", "/")
	if s == "" || strings.HasPrefix(s, "/") || strings.HasSuffix(s, "/") {
		return "", false
	}
	if len(s) >= 2 && s[1] == ':' {
		return "", false
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == ".." {
			return "", false
		}
	}

	trimmed := s
	for strings.HasPrefix(trimmed, "./") {
		trimmed = strings.TrimPrefix(trimmed, "./")
	}
	if trimmed == "" || trimmed == "." || (len(trimmed) >= 2 && trimmed[1] == ':') {
		return "", false
	}
	if !fs.ValidPath(trimmed) {
		return "", false
	}
	return trimmed, true
}

func extractFromZip(archiveBytes []byte, targetBinary string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(archiveBytes), int64(len(archiveBytes)))
	if err != nil {
		return nil, fmt.Errorf("updater: open zip archive: %w", err)
	}
	for _, f := range zr.File {
		if !f.Mode().IsRegular() {
			continue
		}
		safeName, ok := isSafeArchiveEntryPath(f.Name)
		if !ok {
			continue
		}
		if path.Base(safeName) != targetBinary {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("updater: open %q in zip: %w", f.Name, err)
		}
		data, readErr := readBounded(rc, maxBinaryBytes)
		closeErr := rc.Close()
		if readErr != nil {
			return nil, fmt.Errorf("updater: extract %q from zip: %w", f.Name, readErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("updater: close %q in zip: %w", f.Name, closeErr)
		}
		if len(data) == 0 {
			return nil, fmt.Errorf("updater: extracted binary %q is empty", targetBinary)
		}
		return data, nil
	}
	return nil, fmt.Errorf("updater: binary %q not found in zip archive", targetBinary)
}

func extractFromTarGz(archiveBytes []byte, targetBinary string) ([]byte, error) {
	gr, err := gzip.NewReader(bytes.NewReader(archiveBytes))
	if err != nil {
		return nil, fmt.Errorf("updater: open gzip stream: %w", err)
	}
	defer gr.Close()

	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("updater: read tar archive: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		safeName, ok := isSafeArchiveEntryPath(hdr.Name)
		if !ok {
			continue
		}
		if path.Base(safeName) != targetBinary {
			continue
		}
		data, err := readBounded(tr, maxBinaryBytes)
		if err != nil {
			return nil, fmt.Errorf("updater: extract %q from tar.gz: %w", hdr.Name, err)
		}
		if len(data) == 0 {
			return nil, fmt.Errorf("updater: extracted binary %q is empty", targetBinary)
		}
		return data, nil
	}
	return nil, fmt.Errorf("updater: binary %q not found in tar.gz archive", targetBinary)
}
