package codex

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"github.com/hunxuankai/modelfp/internal/adapter"
)

const (
	profileSuffix       = ".config.toml"
	windowsExeErrorText = "Windows requires a native codex.exe on PATH or --codex-bin pointing to it. npm .cmd shims are unsupported."
)

var validProfile = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// CodexHome returns the resolved CODEX_HOME directory, defaulting to ~/.codex.
func CodexHome() string {
	if env := os.Getenv("CODEX_HOME"); env != "" {
		if abs, err := filepath.Abs(env); err == nil {
			return abs
		}
		return filepath.Clean(env)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".codex"
	}
	return filepath.Join(home, ".codex")
}

// DiscoverProfiles scans CodexHome for valid <name>.config.toml files and returns them sorted ascending.
func DiscoverProfiles() ([]string, error) {
	home := CodexHome()
	entries, err := os.ReadDir(home)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var profiles []string
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, profileSuffix) {
			continue
		}
		isRegular := entry.Type().IsRegular()
		if !isRegular {
			if info, statErr := os.Stat(filepath.Join(home, name)); statErr == nil && info.Mode().IsRegular() {
				isRegular = true
			}
		}
		if !isRegular {
			continue
		}
		profile := strings.TrimSuffix(name, profileSuffix)
		if !validProfile.MatchString(profile) {
			continue
		}
		profiles = append(profiles, profile)
	}

	sort.Strings(profiles)
	return profiles, nil
}

func checkProfile(profile string) error {
	if !validProfile.MatchString(profile) {
		return errors.New("Use a nonempty Codex profile name with letters, digits, underscores or hyphens. Run modelfp codex -L to list local profiles.")
	}
	info, err := os.Stat(filepath.Join(CodexHome(), profile+profileSuffix))
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("Cannot find Codex profile %q. Run modelfp codex -L to list local profiles.", profile)
	}
	return nil
}

// SelectProfiles resolves and validates either all discovered profiles or an explicit selection.
func SelectProfiles(selection []string, all bool) ([]string, error) {
	var profiles []string
	if all {
		discovered, err := DiscoverProfiles()
		if err != nil {
			return nil, err
		}
		if len(discovered) == 0 {
			return nil, errors.New("No Codex profiles found. Check CODEX_HOME or ~/.codex.")
		}
		profiles = discovered
	} else if len(selection) > 0 {
		for _, name := range selection {
			if !validProfile.MatchString(name) {
				return nil, errors.New("Use a nonempty Codex profile name with letters, digits, underscores or hyphens. Run modelfp codex -L to list local profiles.")
			}
		}
		seen := make(map[string]struct{}, len(selection))
		profiles = make([]string, 0, len(selection))
		for _, name := range selection {
			key := name
			if runtime.GOOS == "windows" {
				key = strings.ToLower(name)
			}
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			profiles = append(profiles, name)
		}
	} else {
		return nil, nil
	}

	for _, profile := range profiles {
		if err := checkProfile(profile); err != nil {
			return nil, err
		}
	}
	return profiles, nil
}

// BuildTargets constructs adapter targets for the given profile names, or a single default target when empty.
func BuildTargets(profiles []string) []adapter.Target {
	home := CodexHome()
	if len(profiles) == 0 {
		return []adapter.Target{{
			Tool:    "codex",
			Name:    "default",
			Profile: "",
			Detail:  filepath.Join(home, "config.toml"),
		}}
	}
	targets := make([]adapter.Target, len(profiles))
	for i, p := range profiles {
		targets[i] = adapter.Target{
			Tool:    "codex",
			Name:    p,
			Profile: p,
			Detail:  filepath.Join(home, p+profileSuffix),
		}
	}
	return targets
}

// ResolveExecutable locates the native Codex CLI executable, rejecting npm .cmd shims on Windows.
func ResolveExecutable(command string) (string, error) {
	command = strings.TrimSpace(command)
	if command == "" {
		command = "codex"
	}

	if runtime.GOOS == "windows" {
		if strings.EqualFold(command, "codex") {
			for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
				dir := strings.TrimSpace(entry)
				if len(dir) >= 2 && dir[0] == '"' && dir[len(dir)-1] == '"' {
					dir = dir[1 : len(dir)-1]
				}
				if !filepath.IsAbs(dir) {
					continue
				}
				candidate := filepath.Join(dir, "codex.exe")
				if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
					return candidate, nil
				}
			}
			return "", errors.New(windowsExeErrorText)
		}
		if strings.HasSuffix(strings.ToLower(command), ".exe") {
			if filepath.IsAbs(command) || strings.ContainsAny(command, `/\`) {
				info, err := os.Stat(command)
				if err != nil || !info.Mode().IsRegular() {
					return "", fmt.Errorf("Cannot find Codex executable %q.", command)
				}
				if abs, err := filepath.Abs(command); err == nil {
					return abs, nil
				}
				return command, nil
			}
			path, err := exec.LookPath(command)
			if err != nil {
				return "", fmt.Errorf("Cannot find Codex executable %q: %w", command, err)
			}
			return path, nil
		}
		return "", errors.New(windowsExeErrorText)
	}

	if strings.ContainsRune(command, os.PathSeparator) || strings.ContainsRune(command, '/') {
		info, err := os.Stat(command)
		if err != nil || !info.Mode().IsRegular() {
			return "", fmt.Errorf("Cannot find Codex executable %q.", command)
		}
		return command, nil
	}
	path, err := exec.LookPath(command)
	if err != nil {
		return "", err
	}
	return path, nil
}
