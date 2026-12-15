package codex

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"
)

// PrepareLayeredCodexHome prepares an isolated temporary CODEX_HOME for codex app-server
// when a named profile is selected, merging <sourceHome>/config.toml with
// <sourceHome>/<profile>.config.toml and copying auth.json if present.
// When profile is empty, it returns sourceHome directly with a no-op cleanup.
func PrepareLayeredCodexHome(sourceHome, profile string) (tempHome string, cleanup func(), err error) {
	if sourceHome == "" {
		sourceHome = CodexHome()
	}
	if profile == "" {
		return sourceHome, func() {}, nil
	}
	if !validProfile.MatchString(profile) {
		return "", nil, errors.New("Use a nonempty Codex profile name with letters, digits, underscores or hyphens. Run modelfp codex -L to list local profiles.")
	}

	profilePath := filepath.Join(sourceHome, profile+profileSuffix)
	profileInfo, statErr := os.Stat(profilePath)
	if statErr != nil || !profileInfo.Mode().IsRegular() {
		return "", nil, fmt.Errorf("Cannot find Codex profile %q. Run modelfp codex -L to list local profiles.", profile)
	}

	dir, mkErr := os.MkdirTemp("", "modelfp-codex-home-*")
	if mkErr != nil {
		return "", nil, fmt.Errorf("Failed to create temporary CODEX_HOME: %w", mkErr)
	}
	_ = os.Chmod(dir, 0o700)

	succeeded := false
	defer func() {
		if !succeeded {
			_ = os.RemoveAll(dir)
		}
	}()

	var baseMap map[string]any
	basePath := filepath.Join(sourceHome, "config.toml")
	if baseInfo, baseStatErr := os.Stat(basePath); baseStatErr == nil {
		if baseInfo.Mode().IsRegular() {
			if _, decErr := toml.DecodeFile(basePath, &baseMap); decErr != nil {
				return "", nil, fmt.Errorf("Codex config: failed to parse %s: %w", basePath, decErr)
			}
		}
	} else if !os.IsNotExist(baseStatErr) {
		return "", nil, fmt.Errorf("Codex config: failed to inspect %s: %w", basePath, baseStatErr)
	}

	var profileMap map[string]any
	if _, decErr := toml.DecodeFile(profilePath, &profileMap); decErr != nil {
		return "", nil, fmt.Errorf("Codex config: failed to parse %s: %w", profilePath, decErr)
	}

	merged := deepMergeTOML(baseMap, profileMap)

	var encoded bytes.Buffer
	if encErr := toml.NewEncoder(&encoded).Encode(merged); encErr != nil {
		return "", nil, fmt.Errorf("Failed to encode layered Codex config: %w", encErr)
	}

	targetConfig := filepath.Join(dir, "config.toml")
	if writeErr := os.WriteFile(targetConfig, encoded.Bytes(), 0o600); writeErr != nil {
		return "", nil, fmt.Errorf("Failed to write layered Codex config: %w", writeErr)
	}

	for _, fileName := range []string{"auth.json", "installation_id"} {
		srcPath := filepath.Join(sourceHome, fileName)
		if info, statErr := os.Stat(srcPath); statErr == nil && info.Mode().IsRegular() {
			data, readErr := os.ReadFile(srcPath)
			if readErr != nil {
				return "", nil, fmt.Errorf("Failed to read Codex %s: %w", fileName, readErr)
			}
			if writeErr := os.WriteFile(filepath.Join(dir, fileName), data, 0o600); writeErr != nil {
				return "", nil, fmt.Errorf("Failed to copy Codex %s: %w", fileName, writeErr)
			}
		}
	}

	succeeded = true
	return dir, func() { _ = os.RemoveAll(dir) }, nil
}

// deepMergeTOML recursively merges overlay onto base, combining nested map[string]any
// tables while allowing scalar and array values in overlay to override base.
func deepMergeTOML(base, overlay map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(overlay))
	for k, v := range base {
		if sub, ok := v.(map[string]any); ok {
			out[k] = deepMergeTOML(sub, nil)
		} else {
			out[k] = v
		}
	}
	for k, v := range overlay {
		if srcSub, ok := v.(map[string]any); ok {
			if dstSub, ok := out[k].(map[string]any); ok {
				out[k] = deepMergeTOML(dstSub, srcSub)
				continue
			}
			out[k] = deepMergeTOML(nil, srcSub)
			continue
		}
		out[k] = v
	}
	return out
}
