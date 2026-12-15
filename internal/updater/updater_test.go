package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCompareSemver(t *testing.T) {
	tests := []struct {
		name    string
		current string
		latest  string
		want    int
		wantErr bool
	}{
		{name: "older minor", current: "v0.1.0", latest: "v0.2.0", want: -1},
		{name: "equal with and without v", current: "0.2.0", latest: "v0.2.0", want: 0},
		{name: "newer major", current: "v1.0.0", latest: "v0.9.9", want: 1},
		{name: "prerelease older than stable", current: "v0.2.0-rc.1", latest: "v0.2.0", want: -1},
		{name: "stable newer than prerelease", current: "v0.2.0", latest: "v0.2.0-rc.1", want: 1},
		{name: "prerelease ordering", current: "v0.2.0-rc.1", latest: "v0.2.0-rc.2", want: -1},
		{name: "build metadata ignored", current: "v0.2.0+abc123", latest: "v0.2.0+def456", want: 0},
		{name: "dev always older", current: "dev", latest: "v0.0.1", want: -1},
		{name: "empty always older", current: "", latest: "v0.0.1", want: -1},
		{name: "invalid current", current: "not-a-version", latest: "v0.1.0", wantErr: true},
		{name: "invalid latest", current: "v0.1.0", latest: "v1.2", wantErr: true},
		{name: "dev with invalid latest", current: "dev", latest: "bad", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := CompareSemver(tc.current, tc.latest)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("CompareSemver(%q, %q) = (%d, nil), want error", tc.current, tc.latest, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("CompareSemver(%q, %q) unexpected error: %v", tc.current, tc.latest, err)
			}
			if got != tc.want {
				t.Fatalf("CompareSemver(%q, %q) = %d, want %d", tc.current, tc.latest, got, tc.want)
			}
		})
	}
}

func TestExpectedAssetName(t *testing.T) {
	if got := ExpectedAssetName("v0.2.0", "windows", "amd64"); got != "modelfp_0.2.0_windows_amd64.zip" {
		t.Fatalf("got %q, want %q", got, "modelfp_0.2.0_windows_amd64.zip")
	}
	if got := ExpectedAssetName("0.2.0", "linux", "arm64"); got != "modelfp_0.2.0_linux_arm64.tar.gz" {
		t.Fatalf("got %q, want %q", got, "modelfp_0.2.0_linux_arm64.tar.gz")
	}
	if got := ExpectedAssetName("v1.2.3", "darwin", "arm64"); got != "modelfp_1.2.3_darwin_arm64.tar.gz" {
		t.Fatalf("got %q, want %q", got, "modelfp_1.2.3_darwin_arm64.tar.gz")
	}
}

func TestParseChecksum(t *testing.T) {
	validHash := strings.Repeat("a", 64)
	upperHash := strings.Repeat("B", 64)
	text := fmt.Sprintf(
		"# comment\n\n%s  modelfp_0.2.0_linux_amd64.tar.gz\n%s *modelfp_0.2.0_windows_amd64.zip\n",
		validHash,
		upperHash,
	)

	got, err := ParseChecksum(text, "modelfp_0.2.0_linux_amd64.tar.gz")
	if err != nil {
		t.Fatalf("ParseChecksum linux unexpected error: %v", err)
	}
	if got != validHash {
		t.Fatalf("got %q, want %q", got, validHash)
	}

	got, err = ParseChecksum(text, "modelfp_0.2.0_windows_amd64.zip")
	if err != nil {
		t.Fatalf("ParseChecksum windows unexpected error: %v", err)
	}
	if got != strings.ToLower(upperHash) {
		t.Fatalf("got %q, want %q", got, strings.ToLower(upperHash))
	}

	if _, err := ParseChecksum(text, "missing.tar.gz"); err == nil {
		t.Fatal("ParseChecksum missing asset expected error, got nil")
	}
}

func TestApplyUpdateZipWindowsAndTarGzUnix(t *testing.T) {
	t.Run("windows_zip", func(t *testing.T) {
		oldBytes := []byte("old-windows-binary-v0.1.0")
		newBytes := []byte("new-windows-binary-v0.2.0")
		assetName := "modelfp_0.2.0_windows_amd64.zip"
		archiveBytes := buildZipArchive(t, "modelfp_0.2.0/modelfp.exe", newBytes)
		checksumText := fmt.Sprintf("%s  %s\n", sha256Hex(archiveBytes), assetName)

		srv := newMockReleaseServer(t, "v0.2.0", assetName, archiveBytes, checksumText, nil)
		defer srv.Close()

		dir := t.TempDir()
		execPath := filepath.Join(dir, "modelfp.exe")
		if err := os.WriteFile(execPath, oldBytes, 0o755); err != nil {
			t.Fatalf("write initial binary: %v", err)
		}

		info, err := ApplyUpdate(context.Background(), Options{
			Repo:           "hunxuankai/modelfp",
			APIBaseURL:     srv.URL,
			CurrentVersion: "v0.1.0",
			GOOS:           "windows",
			GOARCH:         "amd64",
			HTTPClient:     srv.Client(),
		}, execPath)
		if err != nil {
			t.Fatalf("ApplyUpdate(windows) failed: %v", err)
		}
		if !info.HasUpdate {
			t.Fatalf("expected HasUpdate=true")
		}
		if info.LatestVersion != "v0.2.0" {
			t.Fatalf("LatestVersion = %q, want %q", info.LatestVersion, "v0.2.0")
		}

		gotNew, err := os.ReadFile(execPath)
		if err != nil {
			t.Fatalf("read updated binary: %v", err)
		}
		if !bytes.Equal(gotNew, newBytes) {
			t.Fatalf("updated binary = %q, want %q", gotNew, newBytes)
		}

		gotOld, err := os.ReadFile(execPath + ".old")
		if err != nil {
			t.Fatalf("read .old binary: %v", err)
		}
		if !bytes.Equal(gotOld, oldBytes) {
			t.Fatalf(".old binary = %q, want %q", gotOld, oldBytes)
		}

		assertNoUpdateTempFiles(t, dir)
	})

	t.Run("linux_targz", func(t *testing.T) {
		oldBytes := []byte("old-linux-binary-v0.1.0")
		newBytes := []byte("new-linux-binary-v0.2.0")
		assetName := "modelfp_0.2.0_linux_amd64.tar.gz"
		archiveBytes := buildTarGzArchive(t, "modelfp_0.2.0/modelfp", newBytes)
		checksumText := fmt.Sprintf("%s  %s\n", sha256Hex(archiveBytes), assetName)

		srv := newMockReleaseServer(t, "v0.2.0", assetName, archiveBytes, checksumText, nil)
		defer srv.Close()

		dir := t.TempDir()
		execPath := filepath.Join(dir, "modelfp")
		if err := os.WriteFile(execPath, oldBytes, 0o755); err != nil {
			t.Fatalf("write initial binary: %v", err)
		}

		info, err := ApplyUpdate(context.Background(), Options{
			Repo:           "hunxuankai/modelfp",
			APIBaseURL:     srv.URL,
			CurrentVersion: "v0.1.0",
			GOOS:           "linux",
			GOARCH:         "amd64",
			HTTPClient:     srv.Client(),
		}, execPath)
		if err != nil {
			t.Fatalf("ApplyUpdate(linux) failed: %v", err)
		}
		if !info.HasUpdate {
			t.Fatalf("expected HasUpdate=true")
		}

		gotNew, err := os.ReadFile(execPath)
		if err != nil {
			t.Fatalf("read updated binary: %v", err)
		}
		if !bytes.Equal(gotNew, newBytes) {
			t.Fatalf("updated binary = %q, want %q", gotNew, newBytes)
		}

		if _, err := os.Stat(execPath + ".old"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected no .old file on linux, stat err = %v", err)
		}

		assertNoUpdateTempFiles(t, dir)
	})
}

func TestApplyUpdateRejectsBadChecksum(t *testing.T) {
	oldBytes := []byte("original-binary-content")
	newBytes := []byte("tampered-binary-content")
	assetName := "modelfp_0.2.0_linux_amd64.tar.gz"
	archiveBytes := buildTarGzArchive(t, "modelfp", newBytes)
	badChecksum := fmt.Sprintf("%s  %s\n", strings.Repeat("0", 64), assetName)

	srv := newMockReleaseServer(t, "v0.2.0", assetName, archiveBytes, badChecksum, nil)
	defer srv.Close()

	dir := t.TempDir()
	execPath := filepath.Join(dir, "modelfp")
	if err := os.WriteFile(execPath, oldBytes, 0o755); err != nil {
		t.Fatalf("write initial binary: %v", err)
	}

	_, err := ApplyUpdate(context.Background(), Options{
		Repo:           "hunxuankai/modelfp",
		APIBaseURL:     srv.URL,
		CurrentVersion: "v0.1.0",
		GOOS:           "linux",
		GOARCH:         "amd64",
		HTTPClient:     srv.Client(),
	}, execPath)
	if err == nil {
		t.Fatal("ApplyUpdate expected checksum mismatch error, got nil")
	}

	gotBytes, readErr := os.ReadFile(execPath)
	if readErr != nil {
		t.Fatalf("read binary after failed update: %v", readErr)
	}
	if !bytes.Equal(gotBytes, oldBytes) {
		t.Fatalf("original binary was modified: got %q, want %q", gotBytes, oldBytes)
	}

	assertNoUpdateTempFiles(t, dir)
}

func TestApplyUpdateNoOpWhenUpToDate(t *testing.T) {
	oldBytes := []byte("already-latest-binary")
	assetName := "modelfp_0.2.0_linux_amd64.tar.gz"
	archiveBytes := buildTarGzArchive(t, "modelfp", []byte("unused"))
	checksumText := fmt.Sprintf("%s  %s\n", sha256Hex(archiveBytes), assetName)

	var downloadHits atomic.Int32
	srv := newMockReleaseServer(t, "v0.2.0", assetName, archiveBytes, checksumText, &downloadHits)
	defer srv.Close()

	dir := t.TempDir()
	execPath := filepath.Join(dir, "modelfp")
	if err := os.WriteFile(execPath, oldBytes, 0o755); err != nil {
		t.Fatalf("write initial binary: %v", err)
	}

	info, err := ApplyUpdate(context.Background(), Options{
		Repo:           "hunxuankai/modelfp",
		APIBaseURL:     srv.URL,
		CurrentVersion: "v0.2.0",
		GOOS:           "linux",
		GOARCH:         "amd64",
		HTTPClient:     srv.Client(),
	}, execPath)
	if err != nil {
		t.Fatalf("ApplyUpdate up-to-date returned error: %v", err)
	}
	if info.HasUpdate {
		t.Fatalf("expected HasUpdate=false")
	}
	if downloadHits.Load() != 0 {
		t.Fatalf("expected 0 asset/checksum downloads, got %d", downloadHits.Load())
	}

	gotBytes, err := os.ReadFile(execPath)
	if err != nil {
		t.Fatalf("read binary: %v", err)
	}
	if !bytes.Equal(gotBytes, oldBytes) {
		t.Fatalf("binary modified on no-op: got %q, want %q", gotBytes, oldBytes)
	}
}

func TestCheckLatest404ReturnsErrNoReleases(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
	}))
	defer srv.Close()

	_, err := CheckLatest(context.Background(), Options{
		Repo:           "hunxuankai/modelfp",
		APIBaseURL:     srv.URL,
		CurrentVersion: "v0.1.0",
		HTTPClient:     srv.Client(),
	})
	if !errors.Is(err, ErrNoReleases) {
		t.Fatalf("CheckLatest 404 err = %v, want errors.Is(err, ErrNoReleases)", err)
	}
}

func TestCleanupOldBinary(t *testing.T) {
	dir := t.TempDir()
	execPath := filepath.Join(dir, "modelfp.exe")
	oldPath := execPath + ".old"

	if err := os.WriteFile(execPath, []byte("current"), 0o755); err != nil {
		t.Fatalf("write execPath: %v", err)
	}
	if err := os.WriteFile(oldPath, []byte("stale"), 0o755); err != nil {
		t.Fatalf("write oldPath: %v", err)
	}

	CleanupOldBinary(execPath)

	if _, err := os.Stat(oldPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected .old file to be removed, stat err = %v", err)
	}
	got, err := os.ReadFile(execPath)
	if err != nil {
		t.Fatalf("read execPath: %v", err)
	}
	if string(got) != "current" {
		t.Fatalf("execPath content = %q, want %q", got, "current")
	}

	// Should silently ignore missing file and empty path.
	CleanupOldBinary(execPath)
	CleanupOldBinary("")
}

func TestExtractSafetySkipsSymlinksDirsAndTraversal(t *testing.T) {
	t.Run("isSafeArchiveEntryPath_cases", func(t *testing.T) {
		tests := []struct {
			raw    string
			want   string
			wantOK bool
		}{
			{raw: "modelfp", want: "modelfp", wantOK: true},
			{raw: "bin/modelfp", want: "bin/modelfp", wantOK: true},
			{raw: `bin\modelfp.exe`, want: "bin/modelfp.exe", wantOK: true},
			{raw: "./modelfp", want: "modelfp", wantOK: true},
			{raw: "././bin/modelfp", want: "bin/modelfp", wantOK: true},
			{raw: "", wantOK: false},
			{raw: ".", wantOK: false},
			{raw: "./", wantOK: false},
			{raw: "modelfp/", wantOK: false},
			{raw: "/modelfp", wantOK: false},
			{raw: `\modelfp`, wantOK: false},
			{raw: "../../modelfp", wantOK: false},
			{raw: "../modelfp.exe", wantOK: false},
			{raw: "bin/../modelfp", wantOK: false},
			{raw: "bin/./modelfp", wantOK: false},
			{raw: `C:\modelfp.exe`, wantOK: false},
			{raw: "C:/modelfp", wantOK: false},
			{raw: "./C:/modelfp", wantOK: false},
		}
		for _, tc := range tests {
			got, ok := isSafeArchiveEntryPath(tc.raw)
			if ok != tc.wantOK || got != tc.want {
				t.Errorf("isSafeArchiveEntryPath(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.wantOK)
			}
		}
	})

	t.Run("zip_skips_unsafe_and_extracts_valid", func(t *testing.T) {
		validBytes := []byte("valid-zip-binary-bytes")
		archiveBytes := buildCustomZipArchive(t, []zipTestEntry{
			{name: "modelfp/", mode: fs.ModeDir | 0o755},
			{name: "modelfp.exe/", mode: fs.ModeDir | 0o755},
			{name: "modelfp.exe", mode: fs.ModeSymlink | 0o777, content: []byte("/etc/passwd")},
			{name: "../modelfp.exe", mode: 0o755, content: []byte("traversal-bytes")},
			{name: "../../modelfp.exe", mode: 0o755, content: []byte("deep-traversal-bytes")},
			{name: "/modelfp.exe", mode: 0o755, content: []byte("absolute-bytes")},
			{name: `C:\modelfp.exe`, mode: 0o755, content: []byte("drive-bytes")},
			{name: "modelfp.exe", mode: 0o755, content: validBytes},
		})

		got, err := extractFromZip(archiveBytes, "modelfp.exe")
		if err != nil {
			t.Fatalf("extractFromZip unexpected error: %v", err)
		}
		if !bytes.Equal(got, validBytes) {
			t.Fatalf("extractFromZip got %q, want %q", got, validBytes)
		}
	})

	t.Run("zip_unix_binary_in_subdir_skips_unsafe", func(t *testing.T) {
		validBytes := []byte("valid-zip-unix-binary")
		archiveBytes := buildCustomZipArchive(t, []zipTestEntry{
			{name: "modelfp/", mode: fs.ModeDir | 0o755},
			{name: "modelfp", mode: fs.ModeSymlink | 0o777, content: []byte("target")},
			{name: "../../modelfp", mode: 0o755, content: []byte("traversal-bytes")},
			{name: "/modelfp", mode: 0o755, content: []byte("absolute-bytes")},
			{name: "bin/modelfp", mode: 0o755, content: validBytes},
		})

		got, err := extractFromZip(archiveBytes, "modelfp")
		if err != nil {
			t.Fatalf("extractFromZip(unix) unexpected error: %v", err)
		}
		if !bytes.Equal(got, validBytes) {
			t.Fatalf("extractFromZip(unix) got %q, want %q", got, validBytes)
		}
	})

	t.Run("zip_only_unsafe_returns_error", func(t *testing.T) {
		archiveBytes := buildCustomZipArchive(t, []zipTestEntry{
			{name: "modelfp/", mode: fs.ModeDir | 0o755},
			{name: "modelfp.exe", mode: fs.ModeSymlink | 0o777, content: []byte("target")},
			{name: "../modelfp.exe", mode: 0o755, content: []byte("traversal-bytes")},
			{name: "/modelfp.exe", mode: 0o755, content: []byte("absolute-bytes")},
			{name: `C:\modelfp.exe`, mode: 0o755, content: []byte("drive-bytes")},
		})

		if _, err := extractFromZip(archiveBytes, "modelfp.exe"); err == nil {
			t.Fatal("extractFromZip expected error when archive only contains unsafe/symlink entries, got nil")
		}
	})

	t.Run("targz_skips_unsafe_and_extracts_valid", func(t *testing.T) {
		validBytes := []byte("valid-targz-binary-bytes")
		archiveBytes := buildCustomTarGzArchive(t, []tarTestEntry{
			{name: "modelfp/", typeflag: tar.TypeDir, mode: 0o755},
			{name: "modelfp", typeflag: tar.TypeSymlink, linkname: "/etc/passwd", mode: 0o777},
			{name: "../../modelfp", typeflag: tar.TypeReg, mode: 0o755, content: []byte("traversal-bytes")},
			{name: "/modelfp", typeflag: tar.TypeReg, mode: 0o755, content: []byte("absolute-bytes")},
			{name: "C:/modelfp", typeflag: tar.TypeReg, mode: 0o755, content: []byte("drive-bytes")},
			{name: "bin/modelfp", typeflag: tar.TypeReg, mode: 0o755, content: validBytes},
		})

		got, err := extractFromTarGz(archiveBytes, "modelfp")
		if err != nil {
			t.Fatalf("extractFromTarGz unexpected error: %v", err)
		}
		if !bytes.Equal(got, validBytes) {
			t.Fatalf("extractFromTarGz got %q, want %q", got, validBytes)
		}
	})

	t.Run("targz_only_unsafe_returns_error", func(t *testing.T) {
		archiveBytes := buildCustomTarGzArchive(t, []tarTestEntry{
			{name: "modelfp/", typeflag: tar.TypeDir, mode: 0o755},
			{name: "modelfp", typeflag: tar.TypeSymlink, linkname: "/etc/passwd", mode: 0o777},
			{name: "../../modelfp", typeflag: tar.TypeReg, mode: 0o755, content: []byte("traversal-bytes")},
			{name: "/modelfp", typeflag: tar.TypeReg, mode: 0o755, content: []byte("absolute-bytes")},
			{name: "C:/modelfp", typeflag: tar.TypeReg, mode: 0o755, content: []byte("drive-bytes")},
		})

		if _, err := extractFromTarGz(archiveBytes, "modelfp"); err == nil {
			t.Fatal("extractFromTarGz expected error when archive only contains unsafe/symlink entries, got nil")
		}
	})
}

type zipTestEntry struct {
	name    string
	mode    fs.FileMode
	content []byte
}

func buildCustomZipArchive(t *testing.T, entries []zipTestEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{
			Name:   e.name,
			Method: zip.Deflate,
		}
		hdr.SetMode(e.mode)
		fw, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatalf("zip create header %q: %v", e.name, err)
		}
		if len(e.content) > 0 {
			if _, err := fw.Write(e.content); err != nil {
				t.Fatalf("zip write %q: %v", e.name, err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

type tarTestEntry struct {
	name     string
	typeflag byte
	linkname string
	mode     int64
	content  []byte
}

func buildCustomTarGzArchive(t *testing.T, entries []tarTestEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for _, e := range entries {
		hdr := &tar.Header{
			Name:     e.name,
			Typeflag: e.typeflag,
			Linkname: e.linkname,
			Mode:     e.mode,
			Size:     int64(len(e.content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar write header %q: %v", e.name, err)
		}
		if len(e.content) > 0 {
			if _, err := tw.Write(e.content); err != nil {
				t.Fatalf("tar write body %q: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func newMockReleaseServer(
	t *testing.T,
	tagName string,
	assetName string,
	archiveBytes []byte,
	checksumText string,
	downloadHits *atomic.Int32,
) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/hunxuankai/modelfp/releases/latest":
			if r.Header.Get("Accept") != "application/vnd.github+json" {
				t.Errorf("unexpected Accept header: %q", r.Header.Get("Accept"))
			}
			if r.Header.Get("User-Agent") != "modelfp-updater" {
				t.Errorf("unexpected User-Agent header: %q", r.Header.Get("User-Agent"))
			}
			payload := map[string]any{
				"tag_name": tagName,
				"html_url": "https://github.com/hunxuankai/modelfp/releases/tag/" + tagName,
				"assets": []map[string]any{
					{
						"name":                 assetName,
						"browser_download_url": srv.URL + "/download/" + assetName,
					},
					{
						"name":                 ChecksumsAssetName,
						"browser_download_url": srv.URL + "/download/" + ChecksumsAssetName,
					},
				},
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(payload)
		case "/download/" + assetName:
			if downloadHits != nil {
				downloadHits.Add(1)
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(archiveBytes)
		case "/download/" + ChecksumsAssetName:
			if downloadHits != nil {
				downloadHits.Add(1)
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(checksumText))
		default:
			http.NotFound(w, r)
		}
	}))
	return srv
}

func buildZipArchive(t *testing.T, entryName string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fw, err := zw.Create(entryName)
	if err != nil {
		t.Fatalf("zip create %q: %v", entryName, err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatalf("zip write %q: %v", entryName, err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
	return buf.Bytes()
}

func buildTarGzArchive(t *testing.T, entryName string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	hdr := &tar.Header{
		Name: entryName,
		Mode: 0o755,
		Size: int64(len(content)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatalf("tar write header: %v", err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatalf("tar write body: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func assertNoUpdateTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir %q: %v", dir, err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".modelfp-update-") {
			t.Fatalf("found leftover temp file %q in %q", entry.Name(), dir)
		}
	}
}
