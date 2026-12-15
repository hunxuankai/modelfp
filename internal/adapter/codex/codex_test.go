package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/hunxuankai/modelfp/internal/adapter"
)

func TestCodexHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_CODEX_HELPER") != "1" {
		return
	}

	sepIdx := slices.Index(os.Args, "--")
	var args []string
	if sepIdx >= 0 && sepIdx+1 < len(os.Args) {
		args = os.Args[sepIdx+1:]
	}

	mode := os.Getenv("CODEX_HELPER_MODE")

	emit := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			fmt.Fprintf(os.Stderr, "marshal helper event: %v\n", err)
			os.Exit(2)
		}
		fmt.Fprintln(os.Stdout, string(b))
	}

	switch mode {
	case "appserver_streaming_success", "appserver_403_retry", "appserver_sleep", "appserver_hang_after_complete":
		runAppServerHelper(mode, args, emit)
		return
	}

	stdinBytes, _ := io.ReadAll(os.Stdin)

	switch mode {
	case "success_with_warnings":
		if !slices.Contains(args, "--ephemeral") {
			fmt.Fprintln(os.Stderr, "missing required --ephemeral flag")
			os.Exit(2)
		}
		if slices.Contains(args, "--strict-config") {
			fmt.Fprintln(os.Stderr, "unexpected --strict-config flag")
			os.Exit(2)
		}
		if !slices.Contains(args, "--profile=my-provider") {
			fmt.Fprintf(os.Stderr, "missing --profile=my-provider in args: %v\n", args)
			os.Exit(2)
		}
		if !slices.Contains(args, "--model") || !slices.Contains(args, "gpt-5") {
			fmt.Fprintf(os.Stderr, "missing --model gpt-5 in args: %v\n", args)
			os.Exit(2)
		}
		if !slices.Contains(args, `model_reasoning_effort="medium"`) {
			fmt.Fprintf(os.Stderr, "missing model_reasoning_effort in args: %v\n", args)
			os.Exit(2)
		}
		if len(args) == 0 || args[len(args)-1] != "-" {
			fmt.Fprintf(os.Stderr, "expected trailing '-' stdin arg, got: %v\n", args)
			os.Exit(2)
		}
		if strings.TrimSpace(string(stdinBytes)) != "output 300 numbers" {
			fmt.Fprintf(os.Stderr, "unexpected stdin prompt: %q\n", string(stdinBytes))
			os.Exit(2)
		}

		emit(map[string]any{"type": "thread.started", "thread_id": "thr_test_123"})
		emit(map[string]any{
			"type": "item.completed",
			"item": map[string]any{
				"type":    "error",
				"message": "Model metadata for `custom-x` not found. Defaulting to fallback metadata; this can degrade performance and cause issues.",
			},
		})
		emit(map[string]any{
			"type": "item.completed",
			"item": map[string]any{
				"type":    "error",
				"message": "Codex is ignoring 1 unrecognized configuration setting. Check for typos or deprecated settings.\n- C:\\Users\\secret\\local.config.toml: legacy_flag",
			},
		})
		emit(map[string]any{
			"type": "item.completed",
			"item": map[string]any{
				"type":    "error",
				"message": "Model metadata for `custom-x` not found. Defaulting to fallback metadata; this can degrade performance and cause issues.",
			},
		})
		emit(map[string]any{"type": "turn.started"})
		emit(map[string]any{
			"type": "item.completed",
			"item": map[string]any{"type": "reasoning", "text": "internal thought"},
		})

		nums := make([]string, 305)
		for i := range nums {
			nums[i] = strconv.Itoa((i % 355) + 1)
		}
		emit(map[string]any{
			"type": "item.completed",
			"item": map[string]any{"type": "agent_message", "text": strings.Join(nums, ", ")},
		})
		emit(map[string]any{"type": "turn.completed"})
		os.Exit(0)

	case "toml_config_error":
		fmt.Fprintln(os.Stderr, `Error loading config.toml: C:\Users\alice\.codex\my-provider.config.toml:4:1: unknown field 'bad_key'`)
		fmt.Fprintln(os.Stderr, `  api_key = "sk-secret12345678901234567890"`)
		os.Exit(1)

	case "long_403_reconnect":
		longMsg := buildLongChinese403()
		emit(map[string]any{"type": "thread.started", "thread_id": "thr_403"})
		emit(map[string]any{"type": "turn.started"})
		emit(map[string]any{"type": "error", "message": "Reconnecting... 1/3 (" + longMsg + ")"})
		emit(map[string]any{"type": "error", "message": "Reconnecting... 2/3 (" + longMsg + ")"})
		emit(map[string]any{"type": "error", "message": longMsg})
		emit(map[string]any{"type": "turn.failed", "error": map[string]any{"message": longMsg}})
		os.Exit(1)

	case "sleep":
		time.Sleep(10 * time.Second)
		os.Exit(0)

	default:
		fmt.Fprintf(os.Stderr, "unknown CODEX_HELPER_MODE: %q\n", mode)
		os.Exit(2)
	}
}

func buildLongChinese403() string {
	segment := "当前中转服务已禁止通过非交互式命令行模式调用上游模型接口，请检查账户权限配置、确认当前分组是否开放脚本调用，并在必要时联系服务提供商技术支持排查。"
	var b strings.Builder
	b.WriteString("HTTP 403 Forbidden: ")
	for utf8.RuneCountInString(b.String()) < 650 {
		b.WriteString(segment)
	}
	b.WriteString(" END_MARKER_403")
	return b.String()
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func helperTransport() *CLITransport {
	return &CLITransport{
		Binary:    os.Args[0],
		ExtraArgs: []string{"-test.run=TestCodexHelperProcess", "--"},
	}
}

func helperAppServerTransport() *AppServerTransport {
	return &AppServerTransport{
		Binary:    os.Args[0],
		ExtraArgs: []string{"-test.run=TestCodexHelperProcess", "--"},
	}
}

func runAppServerHelper(mode string, args []string, emit func(any)) {
	if !slices.Contains(args, "app-server") || !slices.Contains(args, "--stdio") {
		fmt.Fprintf(os.Stderr, "missing app-server --stdio in args: %v\n", args)
		os.Exit(2)
	}
	if !slices.Contains(args, "tools.web_search=false") {
		fmt.Fprintf(os.Stderr, "missing tools.web_search=false in args: %v\n", args)
		os.Exit(2)
	}

	if mode == "appserver_sleep" {
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	initializedSeen := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			fmt.Fprintf(os.Stderr, "invalid rpc request: %v\n", err)
			os.Exit(2)
		}

		switch req.Method {
		case "initialize":
			var p struct {
				ClientInfo struct {
					Name    string `json:"name"`
					Version string `json:"version"`
				} `json:"clientInfo"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if p.ClientInfo.Name != "codex-tui" || p.ClientInfo.Version == "" {
				fmt.Fprintf(os.Stderr, "unexpected clientInfo: %+v\n", p.ClientInfo)
				os.Exit(2)
			}
			emit(map[string]any{
				"id":     *req.ID,
				"result": map[string]any{"userAgent": "codex-tui/" + p.ClientInfo.Version},
			})

		case "initialized":
			initializedSeen = true

		case "thread/start":
			if !initializedSeen {
				fmt.Fprintln(os.Stderr, "thread/start arrived before initialized notification")
				os.Exit(2)
			}
			var p struct {
				Cwd            string `json:"cwd"`
				Sandbox        string `json:"sandbox"`
				ApprovalPolicy string `json:"approvalPolicy"`
				Ephemeral      bool   `json:"ephemeral"`
				Model          string `json:"model"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if p.Sandbox != "read-only" || p.ApprovalPolicy != "never" || !p.Ephemeral {
				fmt.Fprintf(os.Stderr, "unexpected thread/start params: %+v\n", p)
				os.Exit(2)
			}
			if mode == "appserver_streaming_success" {
				if !slices.Contains(args, `model_reasoning_effort="medium"`) {
					fmt.Fprintf(os.Stderr, "missing model_reasoning_effort in args: %v\n", args)
					os.Exit(2)
				}
				if p.Model != "gpt-5" {
					fmt.Fprintf(os.Stderr, "expected model gpt-5, got %q\n", p.Model)
					os.Exit(2)
				}
				// Verify layered CODEX_HOME config.toml and auth.json are present.
				codexHome := os.Getenv("CODEX_HOME")
				if _, err := os.Stat(filepath.Join(codexHome, "config.toml")); err != nil {
					fmt.Fprintf(os.Stderr, "missing layered config.toml in %q: %v\n", codexHome, err)
					os.Exit(2)
				}
				if _, err := os.Stat(filepath.Join(codexHome, "auth.json")); err != nil {
					fmt.Fprintf(os.Stderr, "missing layered auth.json in %q: %v\n", codexHome, err)
					os.Exit(2)
				}
			}
			emit(map[string]any{
				"id": *req.ID,
				"result": map[string]any{
					"thread": map[string]any{"id": "thr_appserver_789"},
				},
			})

		case "turn/start":
			var p struct {
				ThreadID string `json:"threadId"`
				Input    []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"input"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if p.ThreadID != "thr_appserver_789" || len(p.Input) != 1 || p.Input[0].Type != "text" {
				fmt.Fprintf(os.Stderr, "unexpected turn/start params: %+v\n", p)
				os.Exit(2)
			}
			emit(map[string]any{
				"id":     *req.ID,
				"result": map[string]any{"turn": map[string]any{"id": "turn_1", "status": "inProgress"}},
			})

			switch mode {
			case "appserver_streaming_success", "appserver_hang_after_complete":
				emit(map[string]any{
					"method": "warning",
					"params": map[string]any{
						"message": "Codex is ignoring 1 unrecognized configuration setting. Check for typos or deprecated settings.\n- C:\\Users\\secret\\my-provider.config.toml: old_opt",
					},
				})
				emit(map[string]any{
					"method": "warning",
					"params": map[string]any{
						"message": "Codex is ignoring 1 unrecognized configuration setting. Check for typos or deprecated settings.\n- C:\\Users\\secret\\my-provider.config.toml: old_opt",
					},
				})

				nums1 := make([]string, 150)
				for i := range nums1 {
					nums1[i] = strconv.Itoa((i % 355) + 1)
				}
				nums2 := make([]string, 150)
				for i := range nums2 {
					nums2[i] = strconv.Itoa(((i + 150) % 355) + 1)
				}
				part1 := strings.Join(nums1, ", ")
				part2 := ", " + strings.Join(nums2, ", ")
				full := part1 + part2

				emit(map[string]any{
					"method": "item/agentMessage/delta",
					"params": map[string]any{"delta": part1},
				})
				emit(map[string]any{
					"method": "item/agentMessage/delta",
					"params": map[string]any{"delta": part2},
				})
				emit(map[string]any{
					"method": "item/completed",
					"params": map[string]any{
						"item": map[string]any{
							"type": "agentMessage",
							"text": full,
						},
					},
				})
				emit(map[string]any{
					"method": "turn/completed",
					"params": map[string]any{
						"turn": map[string]any{
							"id":     "turn_1",
							"status": "completed",
						},
					},
				})
				if mode == "appserver_hang_after_complete" {
					// Simulate an app-server that ignores stdin EOF and keeps waiting.
					time.Sleep(10 * time.Second)
				}

			case "appserver_403_retry":
				errMsg := "HTTP 403 Forbidden: provider rejected client"
				emit(map[string]any{
					"method": "error",
					"params": map[string]any{
						"willRetry": true,
						"error": map[string]any{
							"message": "Reconnecting... 1/3 (" + errMsg + ")",
						},
					},
				})
				emit(map[string]any{
					"method": "error",
					"params": map[string]any{
						"willRetry": true,
						"error": map[string]any{
							"message": "Reconnecting... 2/3 (" + errMsg + ")",
						},
					},
				})
				emit(map[string]any{
					"method": "error",
					"params": map[string]any{
						"willRetry": false,
						"error": map[string]any{
							"message":           errMsg,
							"additionalDetails": "upstream denied access",
						},
					},
				})
				emit(map[string]any{
					"method": "turn/completed",
					"params": map[string]any{
						"turn": map[string]any{
							"id":     "turn_1",
							"status": "failed",
							"error": map[string]any{
								"message":           errMsg,
								"additionalDetails": "upstream denied access",
							},
						},
					},
				})
			}
		}
	}
	os.Exit(0)
}

func TestDiscoverAndSelectProfiles(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)

	writeTestFile(t, filepath.Join(dir, "my-provider.config.toml"), "model = \"gpt-5\"\n")
	writeTestFile(t, filepath.Join(dir, "alpha.config.toml"), "model = \"gpt-5\"\n")
	writeTestFile(t, filepath.Join(dir, "invalid name.config.toml"), "model = \"gpt-5\"\n")
	writeTestFile(t, filepath.Join(dir, "other.toml"), "model = \"gpt-5\"\n")
	if err := os.Mkdir(filepath.Join(dir, "folder.config.toml"), 0o700); err != nil {
		t.Fatalf("mkdir folder.config.toml: %v", err)
	}

	got, err := DiscoverProfiles()
	if err != nil {
		t.Fatalf("DiscoverProfiles failed: %v", err)
	}
	want := []string{"alpha", "my-provider"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DiscoverProfiles() = %v, want %v", got, want)
	}

	allProfiles, err := SelectProfiles(nil, true)
	if err != nil {
		t.Fatalf("SelectProfiles(all=true) failed: %v", err)
	}
	if !reflect.DeepEqual(allProfiles, want) {
		t.Fatalf("SelectProfiles(all=true) = %v, want %v", allProfiles, want)
	}

	if _, err := SelectProfiles([]string{"bad name"}, false); err == nil {
		t.Fatal("expected error for invalid profile name")
	} else if !strings.Contains(err.Error(), "modelfp codex -L") {
		t.Fatalf("expected error to mention 'modelfp codex -L', got %q", err.Error())
	}

	if runtime.GOOS == "windows" {
		deduped, err := SelectProfiles([]string{"My-Provider", "alpha", "my-provider"}, false)
		if err != nil {
			t.Fatalf("SelectProfiles case-insensitive dedupe failed: %v", err)
		}
		if !reflect.DeepEqual(deduped, []string{"My-Provider", "alpha"}) {
			t.Fatalf("SelectProfiles dedupe = %v, want [My-Provider alpha]", deduped)
		}
	} else {
		deduped, err := SelectProfiles([]string{"my-provider", "alpha", "my-provider"}, false)
		if err != nil {
			t.Fatalf("SelectProfiles dedupe failed: %v", err)
		}
		if !reflect.DeepEqual(deduped, []string{"my-provider", "alpha"}) {
			t.Fatalf("SelectProfiles dedupe = %v, want [my-provider alpha]", deduped)
		}
	}

	if _, err := SelectProfiles([]string{"alpha", "missing"}, false); err == nil {
		t.Fatal("expected error for missing profile")
	} else {
		wantErr := `Cannot find Codex profile "missing". Run modelfp codex -L to list local profiles.`
		if err.Error() != wantErr {
			t.Fatalf("missing profile error = %q, want %q", err.Error(), wantErr)
		}
	}

	defaultTargets := BuildTargets(nil)
	if len(defaultTargets) != 1 || defaultTargets[0].Tool != "codex" || defaultTargets[0].Name != "default" || defaultTargets[0].Profile != "" {
		t.Fatalf("unexpected default targets: %+v", defaultTargets)
	}
	if defaultTargets[0].Detail != filepath.Join(CodexHome(), "config.toml") {
		t.Fatalf("unexpected default target detail: %q", defaultTargets[0].Detail)
	}

	profileTargets := BuildTargets([]string{"alpha", "my-provider"})
	if len(profileTargets) != 2 || profileTargets[0].Name != "alpha" || profileTargets[0].Profile != "alpha" || profileTargets[0].Detail != filepath.Join(CodexHome(), "alpha.config.toml") {
		t.Fatalf("unexpected profile targets: %+v", profileTargets)
	}

	emptyDir := t.TempDir()
	t.Setenv("CODEX_HOME", emptyDir)
	if _, err := SelectProfiles(nil, true); err == nil {
		t.Fatal("expected error when no profiles exist with all=true")
	} else if err.Error() != "No Codex profiles found. Check CODEX_HOME or ~/.codex." {
		t.Fatalf("unexpected empty all error: %q", err.Error())
	}

	t.Setenv("CODEX_HOME", filepath.Join(emptyDir, "does-not-exist"))
	missingHomeProfiles, err := DiscoverProfiles()
	if err != nil {
		t.Fatalf("DiscoverProfiles on missing CODEX_HOME failed: %v", err)
	}
	if len(missingHomeProfiles) != 0 {
		t.Fatalf("expected empty profiles on missing CODEX_HOME, got %v", missingHomeProfiles)
	}
}

func TestResolveExecutableWindowsRejectsCmd(t *testing.T) {
	dir := t.TempDir()

	if runtime.GOOS == "windows" {
		cmdShim := filepath.Join(dir, "codex.cmd")
		writeTestFile(t, cmdShim, "@echo off\r\n")

		if _, err := ResolveExecutable(cmdShim); err == nil {
			t.Fatal("expected .cmd shim to be rejected on Windows")
		} else if !strings.Contains(err.Error(), ".cmd") {
			t.Fatalf("expected .cmd error message, got %q", err.Error())
		}

		t.Setenv("PATH", dir)
		if _, err := ResolveExecutable("codex"); err == nil {
			t.Fatal("expected PATH with only codex.cmd to be rejected on Windows")
		}

		exePath := filepath.Join(dir, "codex.exe")
		writeTestFile(t, exePath, "MZ")

		gotExplicit, err := ResolveExecutable(exePath)
		if err != nil {
			t.Fatalf("expected explicit .exe to succeed, got %v", err)
		}
		if !strings.EqualFold(gotExplicit, exePath) {
			t.Fatalf("ResolveExecutable(explicit) = %q, want %q", gotExplicit, exePath)
		}

		t.Setenv("PATH", `"`+dir+`"`)
		gotPath, err := ResolveExecutable("codex")
		if err != nil {
			t.Fatalf("expected quoted PATH entry with codex.exe to succeed, got %v", err)
		}
		if !strings.EqualFold(gotPath, exePath) {
			t.Fatalf("ResolveExecutable(\"codex\") = %q, want %q", gotPath, exePath)
		}
		return
	}

	binPath := filepath.Join(dir, "codex")
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write mock codex binary: %v", err)
	}
	t.Setenv("PATH", dir)
	got, err := ResolveExecutable("codex")
	if err != nil {
		t.Fatalf("ResolveExecutable on PATH failed: %v", err)
	}
	if got != binPath {
		t.Fatalf("ResolveExecutable(\"codex\") = %q, want %q", got, binPath)
	}
}

func TestCLITransportSuccessAndPreTurnWarnings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	t.Setenv("GO_WANT_CODEX_HELPER", "1")
	t.Setenv("CODEX_HELPER_MODE", "success_with_warnings")
	writeTestFile(t, filepath.Join(home, "my-provider.config.toml"), "model = \"gpt-5\"\n")

	tr := helperTransport()
	var states []string
	got := tr.RunSample(
		context.Background(),
		adapter.Target{Tool: "codex", Name: "my-provider", Profile: "my-provider"},
		lmfpd.Challenge{ID: "c1", ExpectedCount: 300, Prompt: "output 300 numbers"},
		adapter.SampleOptions{Model: "gpt-5", Effort: "medium", Timeout: 10 * time.Second},
		func(p adapter.SampleProgress) {
			states = append(states, p.State)
		},
	)

	if got.Error != "" {
		t.Fatalf("unexpected error: %q", got.Error)
	}
	if got.State != "truncated" {
		t.Fatalf("State = %q, want %q", got.State, "truncated")
	}
	if got.Count != 300 {
		t.Fatalf("Count = %d, want 300", got.Count)
	}
	if got.Transport != "cli" {
		t.Fatalf("Transport = %q, want cli", got.Transport)
	}
	if got.TransportSessionID != "thr_test_123" {
		t.Fatalf("TransportSessionID = %q, want thr_test_123", got.TransportSessionID)
	}
	if got.FirstByteMs == nil {
		t.Fatal("expected FirstByteMs to be recorded")
	}
	if !strings.Contains(got.TransportWarning, "Model metadata for `custom-x` not found.") {
		t.Fatalf("missing metadata advisory in TransportWarning: %q", got.TransportWarning)
	}
	if strings.Count(got.TransportWarning, "Model metadata for `custom-x` not found.") != 1 {
		t.Fatalf("expected deduplicated advisory in TransportWarning: %q", got.TransportWarning)
	}
	if !strings.Contains(got.TransportWarning, "Codex is ignoring 1 unrecognized configuration setting. Check for typos or deprecated settings.") {
		t.Fatalf("missing ignored settings advisory in TransportWarning: %q", got.TransportWarning)
	}
	if strings.Contains(got.TransportWarning, "local.config.toml") || strings.Contains(got.TransportWarning, "legacy_flag") {
		t.Fatalf("TransportWarning leaked local path details: %q", got.TransportWarning)
	}
	if !slices.Contains(states, "waiting") || !slices.Contains(states, "streaming") || states[len(states)-1] != "truncated" {
		t.Fatalf("unexpected progress state sequence: %v", states)
	}
}

func TestCLITransportTOMLConfigError(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	t.Setenv("GO_WANT_CODEX_HELPER", "1")
	t.Setenv("CODEX_HELPER_MODE", "toml_config_error")
	writeTestFile(t, filepath.Join(home, "my-provider.config.toml"), "bad_key = true\n")

	tr := helperTransport()
	got := tr.RunSample(
		context.Background(),
		adapter.Target{Tool: "codex", Name: "my-provider", Profile: "my-provider"},
		lmfpd.Challenge{ID: "c1", ExpectedCount: 300, Prompt: "prompt"},
		adapter.SampleOptions{Timeout: 10 * time.Second},
		nil,
	)

	if got.State != "failed" {
		t.Fatalf("State = %q, want failed", got.State)
	}
	wantPrefix := "Codex config: unknown field 'bad_key' ("
	if !strings.HasPrefix(got.Error, wantPrefix) {
		t.Fatalf("Error = %q, want prefix %q", got.Error, wantPrefix)
	}
	if !strings.Contains(got.Error, ":4:1)") {
		t.Fatalf("Error missing line/col location: %q", got.Error)
	}
	if strings.Contains(got.Error, "sk-secret") || strings.Contains(got.Error, "api_key") {
		t.Fatalf("Error leaked TOML source line: %q", got.Error)
	}
}

func TestCLITransportLong403AndReconnect(t *testing.T) {
	t.Setenv("GO_WANT_CODEX_HELPER", "1")
	t.Setenv("CODEX_HELPER_MODE", "long_403_reconnect")

	tr := helperTransport()
	got := tr.RunSample(
		context.Background(),
		adapter.Target{Tool: "codex", Name: "default"},
		lmfpd.Challenge{ID: "c1", ExpectedCount: 300, Prompt: "prompt"},
		adapter.SampleOptions{Timeout: 10 * time.Second},
		nil,
	)

	if got.State != "failed" {
		t.Fatalf("State = %q, want failed", got.State)
	}
	if runeCount := utf8.RuneCountInString(got.Error); runeCount <= 600 {
		t.Fatalf("expected full >600-rune error preserved, got %d runes: %q", runeCount, got.Error)
	}
	if !strings.Contains(got.Error, "HTTP 403 Forbidden:") || !strings.Contains(got.Error, "END_MARKER_403") {
		t.Fatalf("error truncated or missing markers: %q", got.Error)
	}
	if strings.Contains(got.Error, "Reconnecting...") {
		t.Fatalf("expected duplicate reconnect lines stripped, got %q", got.Error)
	}
}

func TestCLITransportTimeoutAndCancel(t *testing.T) {
	t.Setenv("GO_WANT_CODEX_HELPER", "1")
	t.Setenv("CODEX_HELPER_MODE", "sleep")
	tr := helperTransport()

	t.Run("timeout", func(t *testing.T) {
		start := time.Now()
		got := tr.RunSample(
			context.Background(),
			adapter.Target{Tool: "codex", Name: "default"},
			lmfpd.Challenge{ID: "c1", ExpectedCount: 300, Prompt: "prompt"},
			adapter.SampleOptions{Timeout: 250 * time.Millisecond},
			nil,
		)
		elapsed := time.Since(start)
		if elapsed > 3*time.Second {
			t.Fatalf("timeout took too long: %v", elapsed)
		}
		if got.State != "failed" {
			t.Fatalf("State = %q, want failed", got.State)
		}
		if !strings.Contains(got.Error, "Timed out") {
			t.Fatalf("Error = %q, want timeout message", got.Error)
		}
	})

	t.Run("parent cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(150 * time.Millisecond)
			cancel()
		}()
		start := time.Now()
		got := tr.RunSample(
			ctx,
			adapter.Target{Tool: "codex", Name: "default"},
			lmfpd.Challenge{ID: "c1", ExpectedCount: 300, Prompt: "prompt"},
			adapter.SampleOptions{Timeout: 10 * time.Second},
			nil,
		)
		elapsed := time.Since(start)
		if elapsed > 3*time.Second {
			t.Fatalf("cancel took too long: %v", elapsed)
		}
		if got.State != "cancelled" {
			t.Fatalf("State = %q, want cancelled", got.State)
		}
		if got.Error != "Cancelled." {
			t.Fatalf("Error = %q, want Cancelled.", got.Error)
		}
	})
}

func TestAdapterValidateAndDiscover(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	writeTestFile(t, filepath.Join(home, "alpha.config.toml"), "model = \"gpt-5\"\n")

	a := New(os.Args[0])
	if a.Name() != "codex" || a.DisplayName() != "Codex CLI" {
		t.Fatalf("unexpected adapter metadata: %q / %q", a.Name(), a.DisplayName())
	}
	if !reflect.DeepEqual(a.Transports(), []string{"app-server", "cli"}) {
		t.Fatalf("Transports() = %v, want [app-server cli]", a.Transports())
	}

	targets, err := a.Discover(context.Background())
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}
	if len(targets) != 1 || targets[0].Profile != "alpha" {
		t.Fatalf("unexpected Discover targets: %+v", targets)
	}

	if err := a.Validate(context.Background(), targets, adapter.SampleOptions{Transport: "auto"}); err != nil {
		t.Fatalf("Validate(auto) failed: %v", err)
	}
	if err := a.Validate(context.Background(), targets, adapter.SampleOptions{Transport: "app-server"}); err != nil {
		t.Fatalf("Validate(app-server) failed: %v", err)
	}
	if err := a.Validate(context.Background(), targets, adapter.SampleOptions{Transport: "unknown"}); err == nil {
		t.Fatal("expected unknown transport validation error")
	}
	if err := a.Validate(context.Background(), []adapter.Target{{Tool: "codex", Name: "missing", Profile: "missing"}}, adapter.SampleOptions{Transport: "cli"}); err == nil {
		t.Fatal("expected missing profile validation error")
	}

	aEmpty := New("")
	if err := aEmpty.Validate(context.Background(), targets, adapter.SampleOptions{
		Transport: "cli",
		Extra:     map[string]string{"codex_bin": os.Args[0]},
	}); err != nil {
		t.Fatalf("Validate with Extra codex_bin failed: %v", err)
	}

	// Verify RunSample rejects unknown transport and respects pre-cancelled context.
	unknownRes := a.RunSample(context.Background(), targets[0], lmfpd.Challenge{ExpectedCount: 300}, adapter.SampleOptions{Transport: "bogus"}, nil)
	if unknownRes.State != "failed" || !strings.Contains(unknownRes.Error, "Unknown Codex transport") {
		t.Fatalf("unexpected RunSample unknown transport result: %+v", unknownRes)
	}

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelledRes := a.RunSample(cancelledCtx, targets[0], lmfpd.Challenge{ExpectedCount: 300}, adapter.SampleOptions{Transport: "auto"}, nil)
	if cancelledRes.State != "cancelled" || cancelledRes.Error != "Cancelled." {
		t.Fatalf("unexpected RunSample cancelled result: %+v", cancelledRes)
	}
}

func TestPrepareLayeredCodexHomeMergesTOMLAndCopiesAuth(t *testing.T) {
	sourceHome := t.TempDir()

	baseTOML := `model = "gpt-base"
model_provider = "openai"
approval_policy = "on-request"

[model_providers.openai]
name = "OpenAI"
base_url = "https://api.openai.com/v1"
wire_api = "responses"

[model_providers.relay]
name = "Base Relay"
base_url = "https://base.relay.example/v1"
env_key = "RELAY_KEY"
`
	profileTOML := `model = "gpt-5"
model_provider = "relay"

[model_providers.relay]
base_url = "https://override.relay.example/v1"
wire_api = "responses"
`
	authJSON := `{"OPENAI_API_KEY":"sk-test-token-1234567890"}`

	basePath := filepath.Join(sourceHome, "config.toml")
	profilePath := filepath.Join(sourceHome, "my-provider.config.toml")
	authPath := filepath.Join(sourceHome, "auth.json")
	writeTestFile(t, basePath, baseTOML)
	writeTestFile(t, profilePath, profileTOML)
	writeTestFile(t, authPath, authJSON)

	// Empty profile returns sourceHome directly with no-op cleanup.
	defaultHome, defaultCleanup, err := PrepareLayeredCodexHome(sourceHome, "")
	if err != nil {
		t.Fatalf("PrepareLayeredCodexHome default failed: %v", err)
	}
	if defaultHome != sourceHome {
		t.Fatalf("defaultHome = %q, want %q", defaultHome, sourceHome)
	}
	defaultCleanup()
	if _, err := os.Stat(basePath); err != nil {
		t.Fatalf("defaultCleanup must not remove sourceHome: %v", err)
	}

	// Named profile creates isolated temp home with deep-merged config.toml and copied auth.json.
	tempHome, cleanup, err := PrepareLayeredCodexHome(sourceHome, "my-provider")
	if err != nil {
		t.Fatalf("PrepareLayeredCodexHome(my-provider) failed: %v", err)
	}
	if tempHome == sourceHome {
		t.Fatal("expected distinct tempHome for named profile")
	}

	var merged map[string]any
	if _, err := toml.DecodeFile(filepath.Join(tempHome, "config.toml"), &merged); err != nil {
		t.Fatalf("decode merged config.toml: %v", err)
	}
	if merged["model"] != "gpt-5" {
		t.Fatalf("merged model = %v, want gpt-5", merged["model"])
	}
	if merged["model_provider"] != "relay" {
		t.Fatalf("merged model_provider = %v, want relay", merged["model_provider"])
	}
	if merged["approval_policy"] != "on-request" {
		t.Fatalf("merged approval_policy = %v, want on-request (from base)", merged["approval_policy"])
	}

	providers, ok := merged["model_providers"].(map[string]any)
	if !ok {
		t.Fatalf("missing model_providers table: %#v", merged)
	}
	openaiProv, ok := providers["openai"].(map[string]any)
	if !ok || openaiProv["name"] != "OpenAI" {
		t.Fatalf("base provider openai lost during merge: %#v", providers["openai"])
	}
	relayProv, ok := providers["relay"].(map[string]any)
	if !ok {
		t.Fatalf("missing relay provider: %#v", providers)
	}
	if relayProv["name"] != "Base Relay" || relayProv["env_key"] != "RELAY_KEY" {
		t.Fatalf("base relay keys lost during deep merge: %#v", relayProv)
	}
	if relayProv["base_url"] != "https://override.relay.example/v1" || relayProv["wire_api"] != "responses" {
		t.Fatalf("profile relay overrides not applied: %#v", relayProv)
	}

	copiedAuth, err := os.ReadFile(filepath.Join(tempHome, "auth.json"))
	if err != nil {
		t.Fatalf("read copied auth.json: %v", err)
	}
	if string(copiedAuth) != authJSON {
		t.Fatalf("copied auth.json = %q, want %q", string(copiedAuth), authJSON)
	}

	// Verify sourceHome files were never modified.
	gotBase, _ := os.ReadFile(basePath)
	gotProfile, _ := os.ReadFile(profilePath)
	gotAuth, _ := os.ReadFile(authPath)
	if string(gotBase) != baseTOML || string(gotProfile) != profileTOML || string(gotAuth) != authJSON {
		t.Fatal("PrepareLayeredCodexHome modified original files in sourceHome")
	}

	// cleanup removes tempHome cleanly.
	cleanup()
	if _, err := os.Stat(tempHome); !os.IsNotExist(err) {
		t.Fatalf("expected tempHome %q to be removed by cleanup, stat err = %v", tempHome, err)
	}

	// Missing profile fails cleanly.
	if _, _, err := PrepareLayeredCodexHome(sourceHome, "nonexistent"); err == nil {
		t.Fatal("expected error for missing profile")
	}
}

func TestAppServerTransportStreamingSuccess(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	t.Setenv("GO_WANT_CODEX_HELPER", "1")
	t.Setenv("CODEX_HELPER_MODE", "appserver_streaming_success")

	writeTestFile(t, filepath.Join(home, "config.toml"), "model = \"gpt-base\"\n")
	writeTestFile(t, filepath.Join(home, "my-provider.config.toml"), "model = \"gpt-5\"\n")
	writeTestFile(t, filepath.Join(home, "auth.json"), `{"OPENAI_API_KEY":"sk-test-auth"}`)

	tr := helperAppServerTransport()
	var updates []adapter.SampleProgress
	start := time.Now()
	got := tr.RunSample(
		context.Background(),
		adapter.Target{Tool: "codex", Name: "my-provider", Profile: "my-provider"},
		lmfpd.Challenge{ID: "c1", ExpectedCount: 300, Prompt: "output 300 numbers"},
		adapter.SampleOptions{Model: "gpt-5", Effort: "medium", Timeout: 10 * time.Second},
		func(p adapter.SampleProgress) {
			updates = append(updates, p)
		},
	)
	elapsed := time.Since(start)

	if elapsed > 3*time.Second {
		t.Fatalf("app-server run took too long: %v", elapsed)
	}
	if got.Error != "" {
		t.Fatalf("unexpected error: %q", got.Error)
	}
	if got.State != "complete" {
		t.Fatalf("State = %q, want complete", got.State)
	}
	if got.Count != 300 {
		t.Fatalf("Count = %d, want 300", got.Count)
	}
	if got.Transport != "app-server" {
		t.Fatalf("Transport = %q, want app-server", got.Transport)
	}
	if got.TransportSessionID != "thr_appserver_789" {
		t.Fatalf("TransportSessionID = %q, want thr_appserver_789", got.TransportSessionID)
	}
	if got.FirstByteMs == nil {
		t.Fatal("expected FirstByteMs to be recorded")
	}
	if !strings.Contains(got.TransportWarning, "Codex is ignoring 1 unrecognized configuration setting.") {
		t.Fatalf("missing advisory in TransportWarning: %q", got.TransportWarning)
	}
	if strings.Count(got.TransportWarning, "Codex is ignoring 1 unrecognized configuration setting.") != 1 {
		t.Fatalf("expected deduplicated TransportWarning, got: %q", got.TransportWarning)
	}
	if strings.Contains(got.TransportWarning, "my-provider.config.toml") || strings.Contains(got.TransportWarning, "old_opt") {
		t.Fatalf("TransportWarning leaked local path details: %q", got.TransportWarning)
	}

	var streamingCounts []int
	for _, u := range updates {
		if u.State == "streaming" {
			streamingCounts = append(streamingCounts, u.Count)
		}
	}
	if len(streamingCounts) < 2 {
		t.Fatalf("expected live streaming callbacks from deltas, got counts: %v", streamingCounts)
	}
	if streamingCounts[0] != 150 || streamingCounts[1] != 300 {
		t.Fatalf("unexpected delta streaming counts: %v, want [150 300 ...]", streamingCounts)
	}

	// Also verify clean forced shutdown if server ignores stdin EOF after turn/completed.
	t.Run("hang after turn completed still exits cleanly", func(t *testing.T) {
		t.Setenv("CODEX_HELPER_MODE", "appserver_hang_after_complete")
		s := time.Now()
		res := tr.RunSample(
			context.Background(),
			adapter.Target{Tool: "codex", Name: "default"},
			lmfpd.Challenge{ID: "c1", ExpectedCount: 300, Prompt: "output 300 numbers"},
			adapter.SampleOptions{Timeout: 10 * time.Second},
			nil,
		)
		if d := time.Since(s); d > 3*time.Second {
			t.Fatalf("post-turn shutdown took too long: %v", d)
		}
		if res.State != "complete" || res.Error != "" || res.Count != 300 {
			t.Fatalf("post-turn kill misclassified result: %+v", res)
		}
	})
}

func TestAppServerTransport403ErrorAndRetryFiltering(t *testing.T) {
	t.Setenv("GO_WANT_CODEX_HELPER", "1")
	t.Setenv("CODEX_HELPER_MODE", "appserver_403_retry")

	tr := helperAppServerTransport()
	got := tr.RunSample(
		context.Background(),
		adapter.Target{Tool: "codex", Name: "default"},
		lmfpd.Challenge{ID: "c1", ExpectedCount: 300, Prompt: "prompt"},
		adapter.SampleOptions{Timeout: 10 * time.Second},
		nil,
	)

	if got.State != "failed" {
		t.Fatalf("State = %q, want failed", got.State)
	}
	if got.Transport != "app-server" {
		t.Fatalf("Transport = %q, want app-server", got.Transport)
	}
	if strings.Contains(got.Error, "Reconnecting...") {
		t.Fatalf("expected willRetry reconnect noise filtered out, got %q", got.Error)
	}
	want := "HTTP 403 Forbidden: provider rejected client: upstream denied access"
	if got.Error != want {
		t.Fatalf("Error = %q, want %q", got.Error, want)
	}
}

func TestAppServerTransportTimeoutAndCancel(t *testing.T) {
	t.Setenv("GO_WANT_CODEX_HELPER", "1")
	t.Setenv("CODEX_HELPER_MODE", "appserver_sleep")
	tr := helperAppServerTransport()

	t.Run("timeout", func(t *testing.T) {
		start := time.Now()
		got := tr.RunSample(
			context.Background(),
			adapter.Target{Tool: "codex", Name: "default"},
			lmfpd.Challenge{ID: "c1", ExpectedCount: 300, Prompt: "prompt"},
			adapter.SampleOptions{Timeout: 250 * time.Millisecond},
			nil,
		)
		elapsed := time.Since(start)
		if elapsed > 3*time.Second {
			t.Fatalf("timeout took too long: %v", elapsed)
		}
		if got.State != "failed" {
			t.Fatalf("State = %q, want failed", got.State)
		}
		if !strings.Contains(got.Error, "Timed out") {
			t.Fatalf("Error = %q, want timeout message", got.Error)
		}
	})

	t.Run("parent cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(150 * time.Millisecond)
			cancel()
		}()
		start := time.Now()
		got := tr.RunSample(
			ctx,
			adapter.Target{Tool: "codex", Name: "default"},
			lmfpd.Challenge{ID: "c1", ExpectedCount: 300, Prompt: "prompt"},
			adapter.SampleOptions{Timeout: 10 * time.Second},
			nil,
		)
		elapsed := time.Since(start)
		if elapsed > 3*time.Second {
			t.Fatalf("cancel took too long: %v", elapsed)
		}
		if got.State != "cancelled" {
			t.Fatalf("State = %q, want cancelled", got.State)
		}
		if got.Error != "Cancelled." {
			t.Fatalf("Error = %q, want Cancelled.", got.Error)
		}
	})
}

type stubCodexTransport struct {
	name  string
	calls int
	runFn func(ctx context.Context, target adapter.Target, challenge lmfpd.Challenge, opts adapter.SampleOptions, onUpdate func(adapter.SampleProgress)) adapter.SampleProgress
}

func (s *stubCodexTransport) Name() string { return s.name }

func (s *stubCodexTransport) RunSample(
	ctx context.Context,
	target adapter.Target,
	challenge lmfpd.Challenge,
	opts adapter.SampleOptions,
	onUpdate func(adapter.SampleProgress),
) adapter.SampleProgress {
	s.calls++
	return s.runFn(ctx, target, challenge, opts, onUpdate)
}

func TestAdapterAutoFallbacksToAppServerOn403(t *testing.T) {
	ch := lmfpd.Challenge{ID: "c1", ExpectedCount: 300, Prompt: "prompt"}
	tgt := adapter.Target{Tool: "codex", Name: "my-provider", Profile: "my-provider"}

	t.Run("auto falls back to app-server on 403 and succeeds", func(t *testing.T) {
		cliStub := &stubCodexTransport{
			name: "cli",
			runFn: func(_ context.Context, _ adapter.Target, ch lmfpd.Challenge, _ adapter.SampleOptions, onUpdate func(adapter.SampleProgress)) adapter.SampleProgress {
				p := adapter.SampleProgress{
					State:         "failed",
					ExpectedCount: ch.ExpectedCount,
					Transport:     "cli",
					Error:         "HTTP 403 Forbidden: codex exec blocked",
				}
				if onUpdate != nil {
					onUpdate(p)
				}
				return p
			},
		}
		appServerStub := &stubCodexTransport{
			name: "app-server",
			runFn: func(_ context.Context, _ adapter.Target, ch lmfpd.Challenge, _ adapter.SampleOptions, onUpdate func(adapter.SampleProgress)) adapter.SampleProgress {
				p := adapter.SampleProgress{
					State:         "complete",
					Text:          "1, 2, 3",
					Count:         300,
					ExpectedCount: ch.ExpectedCount,
					Transport:     "app-server",
				}
				if onUpdate != nil {
					onUpdate(p)
				}
				return p
			},
		}

		a := &Adapter{
			transports: map[string]adapter.Transport{
				"cli":        cliStub,
				"app-server": appServerStub,
			},
		}

		var seenFailedUpdate bool
		got := a.RunSample(context.Background(), tgt, ch, adapter.SampleOptions{Transport: "auto"}, func(p adapter.SampleProgress) {
			if p.State == "failed" {
				seenFailedUpdate = true
			}
		})

		if cliStub.calls != 1 || appServerStub.calls != 1 {
			t.Fatalf("expected cli=1 app-server=1, got cli=%d app-server=%d", cliStub.calls, appServerStub.calls)
		}
		if got.State != "complete" || got.Transport != "app-server" {
			t.Fatalf("unexpected fallback result: %+v", got)
		}
		if seenFailedUpdate {
			t.Fatal("expected intermediate 403 failed update from cli to be suppressed before fallback")
		}
	})

	t.Run("auto returns app-server failure if fallback also fails", func(t *testing.T) {
		cliStub := &stubCodexTransport{
			name: "cli",
			runFn: func(_ context.Context, _ adapter.Target, ch lmfpd.Challenge, _ adapter.SampleOptions, _ func(adapter.SampleProgress)) adapter.SampleProgress {
				return adapter.SampleProgress{
					State:         "failed",
					ExpectedCount: ch.ExpectedCount,
					Transport:     "cli",
					Error:         "HTTP 403 Forbidden: cli blocked",
				}
			},
		}
		appServerStub := &stubCodexTransport{
			name: "app-server",
			runFn: func(_ context.Context, _ adapter.Target, ch lmfpd.Challenge, _ adapter.SampleOptions, _ func(adapter.SampleProgress)) adapter.SampleProgress {
				return adapter.SampleProgress{
					State:         "failed",
					ExpectedCount: ch.ExpectedCount,
					Transport:     "app-server",
					Error:         "HTTP 403 Forbidden: account disabled",
				}
			},
		}

		a := &Adapter{
			transports: map[string]adapter.Transport{
				"cli":        cliStub,
				"app-server": appServerStub,
			},
		}

		got := a.RunSample(context.Background(), tgt, ch, adapter.SampleOptions{Transport: ""}, nil)
		if cliStub.calls != 1 || appServerStub.calls != 1 {
			t.Fatalf("expected cli=1 app-server=1, got cli=%d app-server=%d", cliStub.calls, appServerStub.calls)
		}
		if got.State != "failed" || got.Transport != "app-server" || !strings.Contains(got.Error, "account disabled") {
			t.Fatalf("expected app-server failure result, got: %+v", got)
		}
	})

	t.Run("auto does NOT fall back on 500 error", func(t *testing.T) {
		cliStub := &stubCodexTransport{
			name: "cli",
			runFn: func(_ context.Context, _ adapter.Target, ch lmfpd.Challenge, _ adapter.SampleOptions, _ func(adapter.SampleProgress)) adapter.SampleProgress {
				return adapter.SampleProgress{
					State:         "failed",
					ExpectedCount: ch.ExpectedCount,
					Transport:     "cli",
					Error:         "HTTP 500 Internal Server Error",
				}
			},
		}
		appServerStub := &stubCodexTransport{
			name: "app-server",
			runFn: func(_ context.Context, _ adapter.Target, ch lmfpd.Challenge, _ adapter.SampleOptions, _ func(adapter.SampleProgress)) adapter.SampleProgress {
				return adapter.SampleProgress{State: "complete", ExpectedCount: ch.ExpectedCount, Transport: "app-server"}
			},
		}

		a := &Adapter{
			transports: map[string]adapter.Transport{
				"cli":        cliStub,
				"app-server": appServerStub,
			},
		}

		got := a.RunSample(context.Background(), tgt, ch, adapter.SampleOptions{Transport: "auto"}, nil)
		if cliStub.calls != 1 || appServerStub.calls != 0 {
			t.Fatalf("expected cli=1 app-server=0 on 500, got cli=%d app-server=%d", cliStub.calls, appServerStub.calls)
		}
		if got.State != "failed" || got.Transport != "cli" {
			t.Fatalf("unexpected 500 result: %+v", got)
		}
	})

	t.Run("explicit cli does NOT fall back on 403", func(t *testing.T) {
		cliStub := &stubCodexTransport{
			name: "cli",
			runFn: func(_ context.Context, _ adapter.Target, ch lmfpd.Challenge, _ adapter.SampleOptions, _ func(adapter.SampleProgress)) adapter.SampleProgress {
				return adapter.SampleProgress{
					State:         "failed",
					ExpectedCount: ch.ExpectedCount,
					Transport:     "cli",
					Error:         "HTTP 403 Forbidden",
				}
			},
		}
		appServerStub := &stubCodexTransport{
			name: "app-server",
			runFn: func(_ context.Context, _ adapter.Target, ch lmfpd.Challenge, _ adapter.SampleOptions, _ func(adapter.SampleProgress)) adapter.SampleProgress {
				return adapter.SampleProgress{State: "complete", ExpectedCount: ch.ExpectedCount, Transport: "app-server"}
			},
		}

		a := &Adapter{
			transports: map[string]adapter.Transport{
				"cli":        cliStub,
				"app-server": appServerStub,
			},
		}

		got := a.RunSample(context.Background(), tgt, ch, adapter.SampleOptions{Transport: "cli"}, nil)
		if cliStub.calls != 1 || appServerStub.calls != 0 {
			t.Fatalf("expected cli=1 app-server=0 for explicit cli, got cli=%d app-server=%d", cliStub.calls, appServerStub.calls)
		}
		if got.State != "failed" || got.Transport != "cli" {
			t.Fatalf("unexpected explicit cli result: %+v", got)
		}
	})

	t.Run("explicit app-server skips cli", func(t *testing.T) {
		cliStub := &stubCodexTransport{
			name: "cli",
			runFn: func(_ context.Context, _ adapter.Target, ch lmfpd.Challenge, _ adapter.SampleOptions, _ func(adapter.SampleProgress)) adapter.SampleProgress {
				return adapter.SampleProgress{State: "complete", ExpectedCount: ch.ExpectedCount, Transport: "cli"}
			},
		}
		appServerStub := &stubCodexTransport{
			name: "app-server",
			runFn: func(_ context.Context, _ adapter.Target, ch lmfpd.Challenge, _ adapter.SampleOptions, _ func(adapter.SampleProgress)) adapter.SampleProgress {
				return adapter.SampleProgress{State: "complete", ExpectedCount: ch.ExpectedCount, Transport: "app-server"}
			},
		}

		a := &Adapter{
			transports: map[string]adapter.Transport{
				"cli":        cliStub,
				"app-server": appServerStub,
			},
		}

		got := a.RunSample(context.Background(), tgt, ch, adapter.SampleOptions{Transport: "app-server"}, nil)
		if cliStub.calls != 0 || appServerStub.calls != 1 {
			t.Fatalf("expected cli=0 app-server=1 for explicit app-server, got cli=%d app-server=%d", cliStub.calls, appServerStub.calls)
		}
		if got.State != "complete" || got.Transport != "app-server" {
			t.Fatalf("unexpected explicit app-server result: %+v", got)
		}
	})
}
