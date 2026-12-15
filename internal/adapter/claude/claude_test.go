package claude

import (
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

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/hunxuankai/modelfp/internal/adapter"
)

func TestClaudeHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_CLAUDE_HELPER") != "1" {
		return
	}

	sepIdx := slices.Index(os.Args, "--")
	var args []string
	if sepIdx >= 0 && sepIdx+1 < len(os.Args) {
		args = os.Args[sepIdx+1:]
	}

	stdinBytes, _ := io.ReadAll(os.Stdin)
	mode := os.Getenv("CLAUDE_HELPER_MODE")

	emit := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			fmt.Fprintf(os.Stderr, "marshal helper event: %v\n", err)
			os.Exit(2)
		}
		fmt.Fprintln(os.Stdout, string(b))
	}

	hasFlagPair := func(flag, value string) bool {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == flag && args[i+1] == value {
				return true
			}
		}
		return false
	}

	switch mode {
	case "streaming_success":
		if !slices.Contains(args, "-p") {
			fmt.Fprintf(os.Stderr, "missing -p flag in args: %v\n", args)
			os.Exit(2)
		}
		if !hasFlagPair("--output-format", "stream-json") {
			fmt.Fprintf(os.Stderr, "missing --output-format stream-json in args: %v\n", args)
			os.Exit(2)
		}
		if !slices.Contains(args, "--verbose") {
			fmt.Fprintf(os.Stderr, "missing --verbose in args: %v\n", args)
			os.Exit(2)
		}
		if !slices.Contains(args, "--no-session-persistence") {
			fmt.Fprintf(os.Stderr, "missing --no-session-persistence in args: %v\n", args)
			os.Exit(2)
		}
		if !hasFlagPair("--tools", "") {
			fmt.Fprintf(os.Stderr, "missing --tools \"\" in args: %v\n", args)
			os.Exit(2)
		}
		if expectedSettings := os.Getenv("CLAUDE_EXPECT_SETTINGS"); expectedSettings != "" {
			if !hasFlagPair("--settings", expectedSettings) {
				fmt.Fprintf(os.Stderr, "missing --settings %q in args: %v\n", expectedSettings, args)
				os.Exit(2)
			}
		}
		if !hasFlagPair("--model", "claude-sonnet-4-5") {
			fmt.Fprintf(os.Stderr, "missing --model claude-sonnet-4-5 in args: %v\n", args)
			os.Exit(2)
		}
		if !hasFlagPair("--effort", "high") {
			fmt.Fprintf(os.Stderr, "missing --effort high in args: %v\n", args)
			os.Exit(2)
		}
		if !slices.Contains(args, "--bare") {
			fmt.Fprintf(os.Stderr, "missing --bare in args: %v\n", args)
			os.Exit(2)
		}
		if strings.TrimSpace(string(stdinBytes)) != "output 300 numbers" {
			fmt.Fprintf(os.Stderr, "unexpected stdin prompt: %q\n", string(stdinBytes))
			os.Exit(2)
		}

		emit(map[string]any{
			"type":       "system",
			"subtype":    "init",
			"session_id": "sess-1",
		})
		emit(map[string]any{
			"type":       "assistant",
			"session_id": "sess-1",
			"message": map[string]any{
				"content": []map[string]any{
					{"type": "text", "text": "1, 2, 3, 4, 5"},
				},
			},
		})

		nums := make([]string, 300)
		for i := range nums {
			nums[i] = strconv.Itoa((i % 355) + 1)
		}
		emit(map[string]any{
			"type":       "result",
			"subtype":    "success",
			"session_id": "sess-1",
			"is_error":   false,
			"result":     strings.Join(nums, ", "),
		})
		os.Exit(0)

	case "stream_event_deltas":
		emit(map[string]any{"type": "system", "session_id": "sess-delta"})
		part1 := make([]string, 150)
		part2 := make([]string, 150)
		for i := 0; i < 150; i++ {
			part1[i] = strconv.Itoa(i + 1)
			part2[i] = strconv.Itoa(i + 151)
		}
		emit(map[string]any{
			"type": "stream_event",
			"event": map[string]any{
				"type": "content_block_delta",
				"delta": map[string]any{
					"type": "text_delta",
					"text": strings.Join(part1, ", ") + ", ",
				},
			},
		})
		emit(map[string]any{
			"type": "stream_event",
			"event": map[string]any{
				"type": "content_block_delta",
				"delta": map[string]any{
					"type": "text_delta",
					"text": strings.Join(part2, ", "),
				},
			},
		})
		emit(map[string]any{
			"type":       "result",
			"subtype":    "success",
			"session_id": "sess-delta",
			"is_error":   false,
			"result":     "",
		})
		os.Exit(0)

	case "result_error_secret":
		emit(map[string]any{"type": "system", "session_id": "sess-err"})
		emit(map[string]any{
			"type":       "result",
			"subtype":    "error",
			"session_id": "sess-err",
			"is_error":   true,
			"result":     "API Error: 403 forbidden with Authorization: Bearer super-secret-token-999999 and key sk-ant-secret12345678901234567890",
		})
		os.Exit(1)

	case "result_errors_array_long":
		longMsg := buildLongClaudeError()
		emit(map[string]any{"type": "system", "session_id": "sess-long-err"})
		emit(map[string]any{
			"type":       "result",
			"subtype":    "error_during_execution",
			"session_id": "sess-long-err",
			"is_error":   true,
			"errors":     []string{longMsg},
		})
		os.Exit(1)

	case "sleep":
		time.Sleep(10 * time.Second)
		os.Exit(0)

	default:
		fmt.Fprintf(os.Stderr, "unknown CLAUDE_HELPER_MODE: %q\n", mode)
		os.Exit(2)
	}
}

func buildLongClaudeError() string {
	segment := "Upstream relay rejected Claude Code non-interactive stream-json request due to policy restriction; verify token scope and endpoint settings. "
	var b strings.Builder
	b.WriteString("API Error 403: ")
	for utf8.RuneCountInString(b.String()) < 650 {
		b.WriteString(segment)
	}
	b.WriteString("END_MARKER_CLAUDE_403")
	return b.String()
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func helperTransport() *CLITransport {
	return &CLITransport{
		Binary:    os.Args[0],
		ExtraArgs: []string{"-test.run=TestClaudeHelperProcess", "--"},
	}
}

func TestBuildTargetsAndSettingsValidation(t *testing.T) {
	// Empty settings paths -> single default target.
	defaultTargets, err := BuildTargets(nil)
	if err != nil {
		t.Fatalf("BuildTargets(nil) failed: %v", err)
	}
	if len(defaultTargets) != 1 ||
		defaultTargets[0].Tool != "claude" ||
		defaultTargets[0].Name != "default" ||
		defaultTargets[0].Profile != "" ||
		defaultTargets[0].Detail != "Claude Code 默认配置" {
		t.Fatalf("unexpected default targets: %+v", defaultTargets)
	}

	dir := t.TempDir()
	workPath := filepath.Join(dir, "work.json")
	personalPath := filepath.Join(dir, "personal.json")
	writeTestFile(t, workPath, `{"env":{"ANTHROPIC_BASE_URL":"https://example.test"}}`)
	writeTestFile(t, personalPath, `{}`)

	// Valid settings files + deduplication preserving order.
	dupInput := []string{workPath, personalPath, workPath}
	if runtime.GOOS == "windows" {
		dupInput = []string{workPath, personalPath, strings.ToUpper(workPath)}
	}
	targets, err := BuildTargets(dupInput)
	if err != nil {
		t.Fatalf("BuildTargets(valid) failed: %v", err)
	}
	if len(targets) != 2 {
		t.Fatalf("expected 2 deduplicated targets, got %d: %+v", len(targets), targets)
	}
	if targets[0].Tool != "claude" || targets[0].Name != "work.json" || targets[0].Profile != workPath || targets[0].Detail != workPath {
		t.Fatalf("unexpected targets[0]: %+v", targets[0])
	}
	if targets[1].Tool != "claude" || targets[1].Name != "personal.json" || targets[1].Profile != personalPath || targets[1].Detail != personalPath {
		t.Fatalf("unexpected targets[1]: %+v", targets[1])
	}

	// Same basename in different directories -> disambiguated names.
	sameA := filepath.Join(dir, "team-a", "settings.json")
	sameB := filepath.Join(dir, "team-b", "settings.json")
	writeTestFile(t, sameA, `{"model":"sonnet"}`)
	writeTestFile(t, sameB, `{"model":"opus"}`)

	disambigTargets, err := BuildTargets([]string{sameA, sameB})
	if err != nil {
		t.Fatalf("BuildTargets(disambig) failed: %v", err)
	}
	if len(disambigTargets) != 2 {
		t.Fatalf("expected 2 targets, got %d", len(disambigTargets))
	}
	if disambigTargets[0].Name == disambigTargets[1].Name {
		t.Fatalf("expected disambiguated target names, both got %q", disambigTargets[0].Name)
	}
	if !strings.Contains(disambigTargets[0].Name, "team-a") || !strings.HasSuffix(disambigTargets[0].Name, "settings.json") {
		t.Fatalf("unexpected disambiguated name[0]: %q", disambigTargets[0].Name)
	}
	if !strings.Contains(disambigTargets[1].Name, "team-b") || !strings.HasSuffix(disambigTargets[1].Name, "settings.json") {
		t.Fatalf("unexpected disambiguated name[1]: %q", disambigTargets[1].Name)
	}

	// Missing file rejected.
	missingPath := filepath.Join(dir, "missing.json")
	if _, err := ValidateSettingsFile(missingPath); err == nil {
		t.Fatal("expected error for missing settings file")
	}
	if _, err := BuildTargets([]string{missingPath}); err == nil {
		t.Fatal("expected BuildTargets error for missing settings file")
	}

	// Invalid JSON rejected.
	invalidJSON := filepath.Join(dir, "broken.json")
	writeTestFile(t, invalidJSON, `{not valid json`)
	if _, err := ValidateSettingsFile(invalidJSON); err == nil {
		t.Fatal("expected error for malformed JSON settings file")
	}

	// Non-object JSON rejected (array and null).
	arrayJSON := filepath.Join(dir, "array.json")
	writeTestFile(t, arrayJSON, `["a", "b"]`)
	if _, err := ValidateSettingsFile(arrayJSON); err == nil {
		t.Fatal("expected error for JSON array settings file")
	}

	nullJSON := filepath.Join(dir, "null.json")
	writeTestFile(t, nullJSON, `null`)
	if _, err := ValidateSettingsFile(nullJSON); err == nil {
		t.Fatal("expected error for JSON null settings file")
	}

	// Directory rejected.
	if _, err := ValidateSettingsFile(dir); err == nil {
		t.Fatal("expected error for directory passed as settings file")
	}

	// ResolveExecutable behavior.
	if got, err := ResolveExecutable(os.Args[0]); err != nil {
		t.Fatalf("ResolveExecutable(explicit) failed: %v", err)
	} else if !filepath.IsAbs(got) {
		t.Fatalf("expected absolute path from ResolveExecutable, got %q", got)
	}

	if _, err := ResolveExecutable(filepath.Join(dir, "nonexistent-claude-bin")); err == nil {
		t.Fatal("expected error for nonexistent explicit executable")
	}

	if runtime.GOOS == "windows" {
		dirCmd := filepath.Join(dir, "path-cmd")
		dirExe := filepath.Join(dir, "path-exe")
		cmdPath := filepath.Join(dirCmd, "claude.cmd")
		exePath := filepath.Join(dirExe, "claude.exe")
		writeTestFile(t, cmdPath, "@echo off\r\n")
		writeTestFile(t, exePath, "MZ")

		// Prefer native claude.exe over claude.cmd even when cmd dir comes first on PATH.
		t.Setenv("PATH", dirCmd+string(os.PathListSeparator)+dirExe)
		got, err := ResolveExecutable("claude")
		if err != nil {
			t.Fatalf("ResolveExecutable(claude) with exe+cmd failed: %v", err)
		}
		if !strings.EqualFold(got, exePath) {
			t.Fatalf("ResolveExecutable(claude) = %q, want native %q", got, exePath)
		}

		// Fall back to shim when native claude.exe is not present.
		t.Setenv("PATH", dirCmd)
		gotShim, err := ResolveExecutable("claude")
		if err != nil {
			t.Fatalf("ResolveExecutable(claude) with shim only failed: %v", err)
		}
		if !strings.EqualFold(gotShim, cmdPath) {
			t.Fatalf("ResolveExecutable(claude) shim = %q, want %q", gotShim, cmdPath)
		}
	}
}

func TestCLITransportStreamingSuccess(t *testing.T) {
	dir := t.TempDir()
	settingsFile := filepath.Join(dir, "work.json")
	writeTestFile(t, settingsFile, `{"env":{"ANTHROPIC_BASE_URL":"https://proxy.example"}}`)

	t.Setenv("GO_WANT_CLAUDE_HELPER", "1")
	t.Setenv("CLAUDE_HELPER_MODE", "streaming_success")
	t.Setenv("CLAUDE_EXPECT_SETTINGS", settingsFile)

	tr := helperTransport()
	var updates []adapter.SampleProgress
	got := tr.RunSample(
		context.Background(),
		adapter.Target{Tool: "claude", Name: "work.json", Profile: settingsFile, Detail: settingsFile},
		lmfpd.Challenge{ID: "c1", ExpectedCount: 300, Prompt: "output 300 numbers"},
		adapter.SampleOptions{
			Model:   "claude-sonnet-4-5",
			Effort:  "high",
			Timeout: 10 * time.Second,
			Extra:   map[string]string{"bare": "true"},
		},
		func(p adapter.SampleProgress) {
			updates = append(updates, p)
		},
	)

	if got.Error != "" {
		t.Fatalf("unexpected error: %q", got.Error)
	}
	if got.State != "complete" {
		t.Fatalf("State = %q, want complete", got.State)
	}
	if got.Count != 300 {
		t.Fatalf("Count = %d, want 300", got.Count)
	}
	if got.Transport != "cli" {
		t.Fatalf("Transport = %q, want cli", got.Transport)
	}
	if got.TransportSessionID != "sess-1" {
		t.Fatalf("TransportSessionID = %q, want sess-1", got.TransportSessionID)
	}
	if got.FirstByteMs == nil {
		t.Fatal("expected FirstByteMs to be recorded")
	}

	var sawWaiting, sawStreaming bool
	var streamingCount int
	for _, u := range updates {
		if u.State == "waiting" {
			sawWaiting = true
		}
		if u.State == "streaming" {
			sawStreaming = true
			streamingCount = u.Count
			if u.FirstByteMs == nil {
				t.Fatal("expected streaming update to include FirstByteMs")
			}
		}
	}
	if !sawWaiting || !sawStreaming {
		t.Fatalf("expected waiting and streaming updates, got %+v", updates)
	}
	if streamingCount != 5 {
		t.Fatalf("expected streaming partial count 5, got %d", streamingCount)
	}
	if len(updates) == 0 || updates[len(updates)-1].State != "complete" {
		t.Fatalf("expected final update state complete, got %+v", updates)
	}

	// Verify stream_event delta accumulation and fallback when result text is empty.
	t.Run("stream_event_deltas", func(t *testing.T) {
		t.Setenv("CLAUDE_HELPER_MODE", "stream_event_deltas")
		t.Setenv("CLAUDE_EXPECT_SETTINGS", "")

		var deltaUpdates []adapter.SampleProgress
		deltaGot := tr.RunSample(
			context.Background(),
			adapter.Target{Tool: "claude", Name: "default"},
			lmfpd.Challenge{ID: "c2", ExpectedCount: 300, Prompt: "prompt"},
			adapter.SampleOptions{Timeout: 10 * time.Second},
			func(p adapter.SampleProgress) {
				deltaUpdates = append(deltaUpdates, p)
			},
		)

		if deltaGot.Error != "" {
			t.Fatalf("unexpected delta error: %q", deltaGot.Error)
		}
		if deltaGot.State != "complete" {
			t.Fatalf("delta State = %q, want complete", deltaGot.State)
		}
		if deltaGot.Count != 300 {
			t.Fatalf("delta Count = %d, want 300", deltaGot.Count)
		}
		if deltaGot.TransportSessionID != "sess-delta" {
			t.Fatalf("delta TransportSessionID = %q, want sess-delta", deltaGot.TransportSessionID)
		}
		if deltaGot.FirstByteMs == nil {
			t.Fatal("expected FirstByteMs for stream_event deltas")
		}
		streamingEvents := 0
		for _, u := range deltaUpdates {
			if u.State == "streaming" {
				streamingEvents++
			}
		}
		if streamingEvents < 2 {
			t.Fatalf("expected >= 2 streaming updates from deltas, got %d", streamingEvents)
		}
	})
}

func TestCLITransportResultErrorAndRedaction(t *testing.T) {
	t.Setenv("GO_WANT_CLAUDE_HELPER", "1")
	tr := helperTransport()

	t.Run("result_is_error_redacts_secrets", func(t *testing.T) {
		t.Setenv("CLAUDE_HELPER_MODE", "result_error_secret")
		got := tr.RunSample(
			context.Background(),
			adapter.Target{Tool: "claude", Name: "default"},
			lmfpd.Challenge{ID: "c1", ExpectedCount: 300, Prompt: "prompt"},
			adapter.SampleOptions{Timeout: 10 * time.Second},
			nil,
		)

		if got.State != "failed" {
			t.Fatalf("State = %q, want failed", got.State)
		}
		if !strings.Contains(got.Error, "API Error: 403 forbidden") {
			t.Fatalf("Error missing API error text: %q", got.Error)
		}
		if strings.Contains(got.Error, "super-secret-token-999999") || strings.Contains(got.Error, "sk-ant-secret12345678901234567890") {
			t.Fatalf("Error leaked secret: %q", got.Error)
		}
		if !strings.Contains(got.Error, "[REDACTED]") {
			t.Fatalf("Error missing [REDACTED] marker: %q", got.Error)
		}
	})

	t.Run("result_errors_array_preserves_long_message", func(t *testing.T) {
		t.Setenv("CLAUDE_HELPER_MODE", "result_errors_array_long")
		got := tr.RunSample(
			context.Background(),
			adapter.Target{Tool: "claude", Name: "default"},
			lmfpd.Challenge{ID: "c1", ExpectedCount: 300, Prompt: "prompt"},
			adapter.SampleOptions{Timeout: 10 * time.Second},
			nil,
		)

		if got.State != "failed" {
			t.Fatalf("State = %q, want failed", got.State)
		}
		if runeCount := utf8.RuneCountInString(got.Error); runeCount <= 600 {
			t.Fatalf("expected full >600-rune error without truncation, got %d runes: %q", runeCount, got.Error)
		}
		if !strings.Contains(got.Error, "END_MARKER_CLAUDE_403") {
			t.Fatalf("error truncated, missing end marker: %q", got.Error)
		}
	})
}

func TestCLITransportTimeoutAndCancel(t *testing.T) {
	t.Setenv("GO_WANT_CLAUDE_HELPER", "1")
	t.Setenv("CLAUDE_HELPER_MODE", "sleep")
	tr := helperTransport()

	t.Run("timeout", func(t *testing.T) {
		start := time.Now()
		got := tr.RunSample(
			context.Background(),
			adapter.Target{Tool: "claude", Name: "default"},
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
			adapter.Target{Tool: "claude", Name: "default"},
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
	dir := t.TempDir()
	validSettings := filepath.Join(dir, "valid.json")
	writeTestFile(t, validSettings, `{"model":"claude-sonnet-4-5"}`)
	invalidSettings := filepath.Join(dir, "invalid.json")
	writeTestFile(t, invalidSettings, `{broken`)

	a := New(os.Args[0])
	if a.Name() != "claude" || a.DisplayName() != "Claude Code" {
		t.Fatalf("unexpected adapter metadata: %q / %q", a.Name(), a.DisplayName())
	}
	if !reflect.DeepEqual(a.Transports(), []string{"cli"}) {
		t.Fatalf("Transports() = %v, want [cli]", a.Transports())
	}

	targets, err := a.Discover(context.Background())
	if err != nil {
		t.Fatalf("Discover failed: %v", err)
	}
	if len(targets) != 1 || targets[0].Tool != "claude" || targets[0].Name != "default" || targets[0].Profile != "" {
		t.Fatalf("unexpected Discover targets: %+v", targets)
	}

	// Validate default, auto, cli, and valid settings profile.
	if err := a.Validate(context.Background(), targets, adapter.SampleOptions{Transport: ""}); err != nil {
		t.Fatalf("Validate(empty transport) failed: %v", err)
	}
	if err := a.Validate(context.Background(), targets, adapter.SampleOptions{Transport: "auto"}); err != nil {
		t.Fatalf("Validate(auto) failed: %v", err)
	}
	if err := a.Validate(context.Background(), []adapter.Target{{Tool: "claude", Name: "valid.json", Profile: validSettings}}, adapter.SampleOptions{Transport: "cli"}); err != nil {
		t.Fatalf("Validate(valid settings) failed: %v", err)
	}

	// Reject unknown transport and invalid/missing settings profile.
	if err := a.Validate(context.Background(), targets, adapter.SampleOptions{Transport: "unknown"}); err == nil {
		t.Fatal("expected unknown transport validation error")
	}
	if err := a.Validate(context.Background(), []adapter.Target{{Tool: "claude", Name: "invalid.json", Profile: invalidSettings}}, adapter.SampleOptions{Transport: "cli"}); err == nil {
		t.Fatal("expected invalid settings validation error")
	}
	if err := a.Validate(context.Background(), []adapter.Target{{Tool: "claude", Name: "missing.json", Profile: filepath.Join(dir, "missing.json")}}, adapter.SampleOptions{Transport: "cli"}); err == nil {
		t.Fatal("expected missing settings validation error")
	}

	// Honor Extra["claude_bin"].
	aEmpty := New("")
	if err := aEmpty.Validate(context.Background(), targets, adapter.SampleOptions{
		Transport: "cli",
		Extra:     map[string]string{"claude_bin": os.Args[0]},
	}); err != nil {
		t.Fatalf("Validate with Extra claude_bin failed: %v", err)
	}

	// RunSample rejects unknown transport and respects pre-cancelled context.
	unknownRes := a.RunSample(context.Background(), targets[0], lmfpd.Challenge{ExpectedCount: 300}, adapter.SampleOptions{Transport: "bogus"}, nil)
	if unknownRes.State != "failed" || !strings.Contains(unknownRes.Error, "Unknown Claude transport") {
		t.Fatalf("unexpected RunSample unknown transport result: %+v", unknownRes)
	}

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelledRes := a.RunSample(cancelledCtx, targets[0], lmfpd.Challenge{ExpectedCount: 300}, adapter.SampleOptions{Transport: "auto"}, nil)
	if cancelledRes.State != "cancelled" || cancelledRes.Error != "Cancelled." {
		t.Fatalf("unexpected RunSample cancelled result: %+v", cancelledRes)
	}

	// Nil-receiver safety on both Adapter and CLITransport.
	var nilAdapter *Adapter
	if nilAdapter.Name() != "claude" || nilAdapter.DisplayName() != "Claude Code" {
		t.Fatalf("nil Adapter metadata mismatch: %q / %q", nilAdapter.Name(), nilAdapter.DisplayName())
	}
	if nilAdapter.Transports() != nil {
		t.Fatalf("nil Adapter Transports() = %v, want nil", nilAdapter.Transports())
	}
	if _, err := nilAdapter.Discover(context.Background()); err != nil {
		t.Fatalf("nil Adapter Discover() failed: %v", err)
	}
	if err := nilAdapter.Validate(context.Background(), nil, adapter.SampleOptions{}); err == nil {
		t.Fatal("expected nil Adapter Validate() to fail")
	}
	nilRun := nilAdapter.RunSample(context.Background(), adapter.Target{Tool: "claude", Name: "default"}, lmfpd.Challenge{ExpectedCount: 300}, adapter.SampleOptions{}, nil)
	if nilRun.State != "failed" {
		t.Fatalf("nil Adapter RunSample() state = %q, want failed", nilRun.State)
	}

	var nilTransport *CLITransport
	if nilTransport.Name() != "cli" {
		t.Fatalf("nil CLITransport Name() = %q, want cli", nilTransport.Name())
	}
	nilTrRun := nilTransport.RunSample(context.Background(), adapter.Target{Tool: "claude", Name: "default"}, lmfpd.Challenge{ExpectedCount: 300}, adapter.SampleOptions{}, nil)
	if nilTrRun.State != "failed" {
		t.Fatalf("nil CLITransport RunSample() state = %q, want failed", nilTrRun.State)
	}
}
