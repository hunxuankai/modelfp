package updater

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// ReplaceExecutable writes newBytes to a unique sibling temp file and replaces execPath.
// On Windows, the existing executable is first moved to execPath+".old" (with rollback if
// installing the new binary fails); on Unix platforms, os.Rename replaces execPath atomically.
func ReplaceExecutable(execPath string, newBytes []byte, goos string) error {
	if strings.TrimSpace(execPath) == "" {
		return errors.New("updater: empty executable path")
	}
	if len(newBytes) == 0 {
		return errors.New("updater: empty executable payload")
	}
	if strings.TrimSpace(goos) == "" {
		goos = runtime.GOOS
	}

	dir := filepath.Dir(execPath)
	tempPath, err := writeSiblingTempFile(dir, newBytes, goos)
	if err != nil {
		return err
	}

	installed := false
	defer func() {
		if !installed {
			_ = os.Remove(tempPath)
		}
	}()

	if goos == "windows" {
		oldPath := execPath + ".old"
		_ = os.Remove(oldPath)

		movedOld := false
		if err := os.Rename(execPath, oldPath); err == nil {
			movedOld = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("updater: move existing executable to %s: %w", oldPath, err)
		}

		if err := os.Rename(tempPath, execPath); err != nil {
			if movedOld {
				_ = os.Rename(oldPath, execPath)
			}
			return fmt.Errorf("updater: install updated executable: %w", err)
		}
		installed = true
		return nil
	}

	if err := os.Rename(tempPath, execPath); err != nil {
		return fmt.Errorf("updater: replace executable: %w", err)
	}
	installed = true
	return nil
}

// CleanupOldBinary removes any leftover "<execPath>.old" binary created during a Windows self-update.
func CleanupOldBinary(execPath string) {
	if strings.TrimSpace(execPath) == "" {
		return
	}
	_ = os.Remove(execPath + ".old")
}

func writeSiblingTempFile(dir string, data []byte, goos string) (string, error) {
	var (
		f        *os.File
		tempPath string
		err      error
	)

	for range 5 {
		var rnd [8]byte
		if _, err = rand.Read(rnd[:]); err != nil {
			return "", fmt.Errorf("updater: generate temp filename: %w", err)
		}
		tempPath = filepath.Join(dir, ".modelfp-update-"+hex.EncodeToString(rnd[:]))
		f, err = os.OpenFile(tempPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("updater: create temp executable: %w", err)
		}
	}
	if err != nil {
		return "", fmt.Errorf("updater: create temp executable: %w", err)
	}

	writeOK := false
	defer func() {
		if !writeOK {
			_ = os.Remove(tempPath)
		}
	}()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("updater: write temp executable: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("updater: sync temp executable: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("updater: close temp executable: %w", err)
	}
	if goos != "windows" {
		if err := os.Chmod(tempPath, 0o755); err != nil {
			return "", fmt.Errorf("updater: chmod temp executable: %w", err)
		}
	}

	writeOK = true
	return tempPath, nil
}
