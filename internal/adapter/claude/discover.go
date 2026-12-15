package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/hunxuankai/modelfp/internal/adapter"
)

const defaultDetail = "Claude Code 默认配置"

// ResolveExecutable locates the Claude Code CLI executable.
// On Windows, when command defaults to "claude", a native claude.exe on PATH is preferred
// before falling back to exec.LookPath (which may resolve a shim).
func ResolveExecutable(command string) (string, error) {
	command = strings.TrimSpace(command)
	if command == "" {
		command = "claude"
	}

	if filepath.IsAbs(command) || strings.ContainsRune(command, os.PathSeparator) || strings.ContainsRune(command, '/') {
		info, err := os.Stat(command)
		if err != nil || !info.Mode().IsRegular() {
			return "", fmt.Errorf("Cannot find Claude executable %q.", command)
		}
		if abs, err := filepath.Abs(command); err == nil {
			return abs, nil
		}
		return filepath.Clean(command), nil
	}

	if runtime.GOOS == "windows" && strings.EqualFold(command, "claude") {
		if native := findNativeWindowsExe("claude.exe"); native != "" {
			return native, nil
		}
	}

	path, err := exec.LookPath(command)
	if err != nil {
		return "", fmt.Errorf("Cannot find Claude executable %q on PATH: %w", command, err)
	}
	return path, nil
}

func findNativeWindowsExe(exeName string) string {
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		dir := strings.TrimSpace(entry)
		if len(dir) >= 2 && dir[0] == '"' && dir[len(dir)-1] == '"' {
			dir = dir[1 : len(dir)-1]
		}
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, exeName)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			return filepath.Clean(candidate)
		}
	}
	return ""
}

// ValidateSettingsFile verifies that path points to an existing regular file containing a JSON object,
// returning its cleaned absolute path.
func ValidateSettingsFile(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("Claude settings file path cannot be empty.")
	}
	abs, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("Cannot resolve Claude settings file %q: %w", path, err)
	}

	info, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("Cannot find Claude settings file %q.", abs)
		}
		return "", fmt.Errorf("Cannot access Claude settings file %q: %w", abs, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("Claude settings path %q is not a regular file.", abs)
	}

	data, err := os.ReadFile(abs)
	if err != nil {
		return "", fmt.Errorf("Cannot read Claude settings file %q: %w", abs, err)
	}

	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil {
		return "", fmt.Errorf("Invalid JSON in Claude settings file %q: %w", abs, err)
	}
	if obj == nil {
		return "", fmt.Errorf("Claude settings file %q must contain a JSON object.", abs)
	}

	return abs, nil
}

func normalizePathKey(p string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

// BuildTargets constructs adapter targets for the given Claude settings file paths,
// or a single default target when settingsPaths is empty.
func BuildTargets(settingsPaths []string) ([]adapter.Target, error) {
	if len(settingsPaths) == 0 {
		return []adapter.Target{{
			Tool:    "claude",
			Name:    "default",
			Profile: "",
			Detail:  defaultDetail,
		}}, nil
	}

	seen := make(map[string]struct{}, len(settingsPaths))
	uniquePaths := make([]string, 0, len(settingsPaths))
	for _, raw := range settingsPaths {
		abs, err := ValidateSettingsFile(raw)
		if err != nil {
			return nil, err
		}
		key := normalizePathKey(abs)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		uniquePaths = append(uniquePaths, abs)
	}

	names := disambiguateTargetNames(uniquePaths)
	targets := make([]adapter.Target, len(uniquePaths))
	for i, abs := range uniquePaths {
		targets[i] = adapter.Target{
			Tool:    "claude",
			Name:    names[i],
			Profile: abs,
			Detail:  abs,
		}
	}
	return targets, nil
}

func disambiguateTargetNames(paths []string) []string {
	names := make([]string, len(paths))
	groups := make(map[string][]int, len(paths))
	for i, p := range paths {
		base := filepath.Base(p)
		names[i] = base
		key := normalizePathKey(base)
		groups[key] = append(groups[key], i)
	}

	for _, indices := range groups {
		if len(indices) <= 1 {
			continue
		}
		segments := make([][]string, len(indices))
		maxLen := 0
		for i, idx := range indices {
			rawParts := strings.Split(filepath.ToSlash(paths[idx]), "/")
			parts := make([]string, 0, len(rawParts))
			for _, part := range rawParts {
				if part != "" {
					parts = append(parts, part)
				}
			}
			segments[i] = parts
			if len(parts) > maxLen {
				maxLen = len(parts)
			}
		}

		resolved := false
		for depth := 2; depth <= maxLen; depth++ {
			candidates := make([]string, len(indices))
			seen := make(map[string]struct{}, len(indices))
			unique := true
			for i, parts := range segments {
				start := len(parts) - depth
				if start < 0 {
					start = 0
				}
				cand := strings.Join(parts[start:], "/")
				candidates[i] = cand
				key := normalizePathKey(cand)
				if _, dup := seen[key]; dup {
					unique = false
					break
				}
				seen[key] = struct{}{}
			}
			if unique {
				for i, idx := range indices {
					names[idx] = candidates[i]
				}
				resolved = true
				break
			}
		}
		if !resolved {
			for _, idx := range indices {
				names[idx] = paths[idx]
			}
		}
	}
	return names
}
