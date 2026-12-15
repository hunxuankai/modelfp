# modelfp Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build `modelfp` (Model Fingerprint / 模型指纹检测工具), a standalone cross-platform Go CLI for detecting LLM fingerprints across Codex profiles and Claude Code with a plugin-extensible adapter architecture, automatic fingerprint bank refresh, dynamic inline TUI (`D` expand/collapse errors), and built-in self-update.

**Architecture:** Clean layered Go packages under `internal/`: `adapter` defines the `Adapter` and `Transport` extension interfaces implemented by `adapter/codex` (L1 `codex exec -p --json --ephemeral`) and `adapter/claude` (L1 `claude -p --output-format stream-json --no-session-persistence`); `data` wraps `github.com/Ikaleio/dubias/sdk/go` with controlled 6h background refresh and synchronous force update; `engine` orchestrates concurrent sampling and `lmfpd.Analyze`; `report` handles redaction, cross-sample error deduplication, JSON IO, and offline re-analysis; `ui` provides Bubble Tea v2 dynamic inline rendering plus non-TTY/JSON fallback; `updater` handles GitHub Releases SHA-256 verification and Windows `.old` atomic replacement.

**Tech Stack:** Go 1.24+ (`go`), `github.com/Ikaleio/dubias/sdk/go`, `github.com/spf13/cobra`, `charm.land/bubbletea/v2`, `charm.land/lipgloss/v2`, `github.com/BurntSushi/toml`, `golang.org/x/term`, GoReleaser, GitHub Actions.

**Working Directory:** `<repo-root>`
**Note for Git Bash on Windows:** Ensure `go` is available on `PATH` in shell invocations.

---

### Task 1: Project Scaffold, License & Dependencies

**Files:**
- Create: `go.mod`
- Create: `.gitignore`
- Create: `LICENSE`
- Create: `internal/version/version.go`
- Create: `cmd/modelfp/main.go`

- [ ] **Step 1: Initialize Go module and dependencies**

Run:
```bash
cd <repo-root>
go mod init github.com/hunxuankai/modelfp
go get github.com/Ikaleio/dubias/sdk/go@latest \
       github.com/spf13/cobra@latest \
       charm.land/bubbletea/v2@latest \
       charm.land/lipgloss/v2@latest \
       github.com/BurntSushi/toml@latest \
       golang.org/x/term@latest
```
Expected: `go.mod` and `go.sum` created with zero errors.

- [ ] **Step 2: Create `.gitignore`, `LICENSE` (MIT), `internal/version/version.go`, and bootstrap `cmd/modelfp/main.go`**

`.gitignore`:
```gitignore
/modelfp
/modelfp.exe
/dist/
*.exe.old
*.test
*.out
.DS_Store
```

`LICENSE`: Standard MIT License (`Copyright (c) 2026 hunxuankai`).

`internal/version/version.go`:
```go
package version

import "fmt"

var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

func Summary() string {
	return fmt.Sprintf("modelfp %s (commit %s, built %s)", Version, Commit, Date)
}
```

`cmd/modelfp/main.go`:
```go
package main

import (
	"fmt"
	"os"

	"github.com/hunxuankai/modelfp/internal/version"
)

func main() {
	fmt.Fprintln(os.Stdout, version.Summary())
}
```

- [ ] **Step 3: Verify build and commit**

Run:
```bash
cd <repo-root>
go mod tidy && go build -o modelfp.exe ./cmd/modelfp && ./modelfp.exe && rm -f modelfp.exe
git add go.mod go.sum .gitignore LICENSE internal/version/version.go cmd/modelfp/main.go
git commit -m "chore: scaffold modelfp Go module, MIT license, and dependencies"
```
Expected: prints `modelfp dev (commit none, built unknown)` and commits cleanly.

---

### Task 2: Report Types, Error Redaction, Deduplication & Offline Re-Analysis (`internal/report`)

**Files:**
- Create: `internal/report/types.go`
- Create: `internal/report/errors.go`
- Create: `internal/report/io.go`
- Test: `internal/report/errors_test.go`
- Test: `internal/report/io_test.go`

- [ ] **Step 1: Write failing tests for error redaction, normalization, deduplication, and offline report IO**

`internal/report/errors_test.go`:
```go
package report

import (
	"strings"
	"testing"
)

func TestRedactSecrets(t *testing.T) {
	in := "Authorization: Bearer sk-abc12345678901234567890 url=https://a.test?api_key=secret99&token=xyz"
	got := RedactSecrets(in)
	if strings.Contains(got, "sk-abc") || strings.Contains(got, "secret99") || strings.Contains(got, "xyz") {
		t.Fatalf("secrets leaked in %q", got)
	}
	if !strings.Contains(got, "Bearer [REDACTED]") || !strings.Contains(got, "api_key=[REDACTED]") {
		t.Fatalf("expected redaction markers in %q", got)
	}
}

func TestGroupErrorsMergesDifferentRequestIDs(t *testing.T) {
	samples := []SampleReport{
		{Index: 1, State: "failed", Error: "Reconnecting... 1/3 (HTTP 403 Forbidden: Provider does not allow codex exec (request_id: req_aaa111)) HTTP 403 Forbidden: Provider does not allow codex exec (request_id: req_aaa111)"},
		{Index: 2, State: "failed", Error: "HTTP 403 Forbidden: Provider does not allow codex exec (request_id: req_bbb222)"},
		{Index: 3, State: "failed", Error: "HTTP 403 Forbidden: Provider does not allow codex exec (request_id: req_ccc333)"},
	}
	groups := GroupSampleErrors(samples)
	if len(groups) != 1 {
		t.Fatalf("expected 1 merged group, got %d: %+v", len(groups), groups)
	}
	if len(groups[0].SampleIndices) != 3 {
		t.Fatalf("expected 3 indices, got %v", groups[0].SampleIndices)
	}
	if !strings.Contains(groups[0].Summary, "HTTP 403 Forbidden") {
		t.Fatalf("unexpected summary: %q", groups[0].Summary)
	}
	if len(groups[0].Details) != 3 {
		t.Fatalf("expected 3 preserved raw details, got %d", len(groups[0].Details))
	}
}
```

`internal/report/io_test.go`:
```go
package report

import (
	"path/filepath"
	"testing"
)

func TestSaveAndLoadRunReport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "report.json")
	in := &RunReport{
		SchemaVersion: SchemaVersion,
		BuiltAt:       "2026-12-12T00:00:00Z",
		Targets: []TargetReport{{
			Tool: "codex",
			Name: "my-provider",
			Samples: []SampleReport{{
				Index:         1,
				State:         "complete",
				Text:          "1, 2, 3",
				ExpectedCount: 300,
				Count:         3,
			}},
		}},
	}
	if err := Save(path, in); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	out, err := Load(path)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if out.BuiltAt != in.BuiltAt || len(out.Targets) != 1 || out.Targets[0].Name != "my-provider" {
		t.Fatalf("round-trip mismatch: %+v", out)
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

Run:
```bash
cd <repo-root> && go test ./internal/report/...
```
Expected: FAIL (undefined symbols).

- [ ] **Step 3: Implement `internal/report/types.go`, `internal/report/errors.go`, and `internal/report/io.go`**

`internal/report/types.go`:
- Define `SchemaVersion = "modelfp-report-v1"`, `RunReport`, `TargetReport`, `SampleReport` (including `Index`, `ChallengeID`, `State`, `Text`, `RawText`, `Count`, `ExpectedCount`, `FirstByteMs`, `ElapsedMs`, `Error`, `Transport`, `TransportSessionID`, `TransportWarning`), and `ErrorGroup` (`SampleIndices []int`, `Summary string`, `Details []SampleErrorDetail`).
- Include `*lmfpd.Analysis` on `TargetReport`.

`internal/report/errors.go`:
- `CleanText(s string) string`: strip ANSI escapes and control chars (except spaces/tabs/newlines normalized cleanly).
- `RedactSecrets(s string) string`: replace `Bearer <tok>`, `sk-[A-Za-z0-9_-]{16,}`, query params `(api[_-]?key|access_token|token|key)=...` with `[REDACTED]`.
- `DeduplicateReconnectLines(lines []string) []string`: drop `Reconnecting... N/M (<reason>)` when `<reason>` is already present.
- `NormalizeErrorKey(msg string) string`: redact secrets, normalize whitespace, replace `request_id[:= ]+...`, `req_[A-Za-z0-9_-]+`, UUIDs, and ISO timestamps with placeholders so identical provider errors merge across samples.
- `SummarizeError(msg string) string`: extract concise single-line summary (prioritize HTTP status + core message, collapse newlines, cap around 120 runes with `…`).
- `GroupSampleErrors(samples []SampleReport) []ErrorGroup`: preserve order of first appearance, merge samples with equal normalized key, preserve each sample's full redacted error in `Details`.

`internal/report/io.go`:
- `Save(path string, r *RunReport) error` (indented JSON, 0644)
- `Load(path string) (*RunReport, error)`
- `Reanalyze(r *RunReport, d *lmfpd.Detector, strict bool) (*RunReport, error)`: build `[]lmfpd.Output` from each target's samples (up to 3), call `d.Analyze(outputs, strict)`, update `BuiltAt` and `Analysis`, return cloned report.

- [ ] **Step 4: Run tests and commit**

Run:
```bash
cd <repo-root> && go test -v ./internal/report/...
git add internal/report
git commit -m "feat(report): add report schema, secret redaction, error grouping, and JSON IO"
```
Expected: PASS and clean commit.

---

### Task 3: Fingerprint Data Manager (`internal/data`)

**Files:**
- Create: `internal/data/manager.go`
- Test: `internal/data/manager_test.go`

- [ ] **Step 1: Write failing tests for local dir loading, cache mtime refresh, and forced sync update**

`internal/data/manager_test.go`:
- Use real `<local-data-dir>` if present (or skip/fallback to synthetic local bank fixture built with `zstd` in `t.TempDir()`) — even better, build a tiny self-contained synthetic `bundle.json` + `shared_detector.bin` or test against `httptest.Server` serving a valid cache copied from a minimal test fixture, PLUS test `ReadCacheHeader` / `CheckRemoteVersion` / atomic cache replacement on `httptest.Server`:
  1. `TestManagerCacheRefreshAndWait`: writes an old-mtime cache file, serves updated `bundle.json` + chunks from `httptest.Server`, calls `mgr.Load(ctx)` (returns cached version immediately), calls `mgr.WaitRefresh(2*time.Second)`, verifies cache file on disk updated atomically.
  2. `TestManagerForceUpdateNoChange`: serves matching SHA-256 `bundle.json`, calls `mgr.ForceUpdate(ctx)`, verifies `Updated == false` and no chunks downloaded.
  3. `TestManagerForceUpdateDownloadsNew`: serves new SHA-256 `bundle.json` + chunks, verifies `Updated == true` and new `BuiltAt` returned.
  4. `TestManagerLoadLocalDir`: when `DataDir` is set, loads offline without HTTP calls.

- [ ] **Step 2: Run tests to verify failure**

Run:
```bash
cd <repo-root> && go test ./internal/data/...
```
Expected: FAIL.

- [ ] **Step 3: Implement `internal/data/manager.go`**

Key design (matching spec §5.4 and `lmfpd/data.go` binary cache format `[u32 LE bundleLen][bundleBytes][detectorBytes]`):
- `DefaultTTL = 6 * time.Hour`
- `DefaultCachePath() string`: mirrors `lmfpd` (`$XDG_CACHE_HOME` / `~/Library/Caches` / `%LOCALAPPDATA%` / `~/.cache` + `/lmfpd/data.bin`) so `modelfp` and `dubias` share the same cache seamlessly.
- `Manager` struct with `Sources []string`, `CachePath string`, `DataDir string`, `TTL time.Duration`, `HTTPClient *http.Client`, plus internal `wg sync.WaitGroup`.
- `Load(ctx context.Context) (*lmfpd.Detector, error)`:
  - If `DataDir != ""`: call `lmfpd.Load(ctx, lmfpd.LoadOptions{Sources: []string{m.DataDir}})`.
  - If cache file does not exist or cannot be parsed by `lmfpd.Load`: download synchronously via `lmfpd.Load(ctx, lmfpd.LoadOptions{Sources: sources, Cache: cachePath})`.
  - If cache exists: load immediately via `lmfpd.Load(ctx, lmfpd.LoadOptions{Sources: sources, Cache: cachePath, TTL: 100 * 365 * 24 * time.Hour})` (preventing SDK's untracked goroutine), inspect cache file mtime; if `time.Since(mtime) >= m.TTL`, spawn tracked goroutine (`m.wg.Add(1)`) calling `m.syncRemote(bgCtx)` to check `bundle.json` SHA-256 and atomically update cache if changed.
- `WaitRefresh(timeout time.Duration)`: waits for `m.wg.Wait()` up to `timeout`.
- `ForceUpdate(ctx context.Context) (UpdateResult, error)`: synchronously queries `bundle.json` across `Sources` in order, compares `files["shared_detector.bin"].sha256` against local cache header; if equal, touches cache mtime and returns `Updated: false`; if newer (or missing), downloads to temp cache file via `lmfpd.Load(ctx, lmfpd.LoadOptions{Sources: []string{workingSource}, Cache: tempCache})`, validates load succeeds, then atomically renames `tempCache -> cachePath` (on Windows, removes destination or replaces safely) and returns `UpdateResult{Updated: true, OldBuiltAt, NewBuiltAt, Source}`.
- `CachedBuiltAt() string`: reads `built_at` quickly from cache header without loading the whole detector.

- [ ] **Step 4: Run tests and commit**

Run:
```bash
cd <repo-root> && go test -v ./internal/data/...
git add internal/data
git commit -m "feat(data): add fingerprint data manager with 6h tracked refresh and force sync"
```
Expected: PASS and clean commit.

---

### Task 4: Adapter Registry & Core Interfaces (`internal/adapter`)

**Files:**
- Create: `internal/adapter/adapter.go`
- Test: `internal/adapter/adapter_test.go`

- [ ] **Step 1: Write failing tests for registry and minimum number / truncation helpers**

`internal/adapter/adapter_test.go`:
```go
package adapter

import "testing"

func TestMinimumNumbersMatchesLMFPD(t *testing.T) {
	cases := map[int]int{
		100: 80,
		150: 83,
		300: 165,
		311: 172,
	}
	for expected, want := range cases {
		if got := MinimumNumbers(expected); got != want {
			t.Fatalf("MinimumNumbers(%d) = %d, want %d", expected, got, want)
		}
	}
}

func TestFinalizeNumbersStrictAndRelaxed(t *testing.T) {
	nums := make([]int, 305)
	for i := range nums {
		nums[i] = (i % 355) + 1
	}
	text, count, state, err := FinalizeNumbers(nums, "raw", 300, false)
	if err != nil || state != "truncated" || count != 300 || text == "" {
		t.Fatalf("relaxed over-count failed: count=%d state=%s err=%v", count, state, err)
	}
	_, count2, state2, err2 := FinalizeNumbers(nums, "raw", 300, true)
	if err2 != nil || state2 != "complete" || count2 != 305 {
		t.Fatalf("strict over-count failed: count=%d state=%s err=%v", count2, state2, err2)
	}
	_, _, _, errShort := FinalizeNumbers(nums[:10], "raw", 300, false)
	if errShort == nil {
		t.Fatal("expected error for too few numbers")
	}
}
```

- [ ] **Step 2: Run tests to verify failure**

Run:
```bash
cd <repo-root> && go test ./internal/adapter/...
```
Expected: FAIL.

- [ ] **Step 3: Implement `internal/adapter/adapter.go`**

Define:
- `Target`, `SampleOptions`, `SampleProgress`, `Transport`, `Adapter` interfaces (exact match to spec §5.1).
- `Registry` with `Register(Adapter)`, `Get(name string) (Adapter, bool)`, `List() []Adapter` (sorted by name).
- `MinimumNumbers(expected int) int`: `max(80, int(math.Ceil(float64(expected)*0.55)))`.
- `FinalizeNumbers(numbers []int, rawText string, expected int, strict bool) (text string, count int, state string, err error)`: shared exact logic used by both Codex and Claude adapters so there is zero drift.

- [ ] **Step 4: Run tests and commit**

Run:
```bash
cd <repo-root> && go test -v ./internal/adapter/...
git add internal/adapter
git commit -m "feat(adapter): define plugin Adapter/Transport interfaces, registry, and number checks"
```
Expected: PASS and clean commit.

---

### Task 5: Codex Adapter — Discovery, Validation & L1 `codex exec` Transport (`internal/adapter/codex`)

**Files:**
- Create: `internal/adapter/codex/discover.go`
- Create: `internal/adapter/codex/cli_transport.go`
- Create: `internal/adapter/codex/codex.go`
- Test: `internal/adapter/codex/codex_test.go`

- [ ] **Step 1: Write failing tests covering profile discovery, Windows executable check, and `codex exec` JSONL replay**

`internal/adapter/codex/codex_test.go`:
- Use Go standard `TestHelperProcess` pattern (`os.Args[0]` with `GO_WANT_HELPER_PROCESS=1` + `HELPER_MODE=...` env var; on Windows `os.Args[0]` is a real `.exe`!).
- Tests:
  1. `TestDiscoverProfilesAndCaseDedupe`: temp `CODEX_HOME` with `my-provider.config.toml`, `alpha.config.toml`, `invalid name.config.toml`, `other.toml`. Verify sorted `["alpha", "my-provider"]`, invalid name rejected in `SelectProfiles`, case-insensitive dedupe on Windows, missing profile error mentions `-L`.
  2. `TestCLITransportSuccessAndPreTurnWarnings`: helper emits `thread.started`, pre-turn `item.completed` error `Model metadata for \`custom-x\` not found...`, pre-turn `item.completed` error `Codex is ignoring 1 unrecognized configuration setting...`, `turn.started`, `item.completed` `reasoning`, `item.completed` `agent_message` (305 numbers), `turn.completed`. Verify `State == "truncated"`, `Count == 300`, `TransportWarning` captures advisories without local paths, `TransportSessionID` populated, and verifies `--strict-config` was NOT passed and `--ephemeral` WAS passed.
  3. `TestCLITransportTOMLConfigError`: helper prints `Error loading config.toml: C:\...\config.toml:4:1: unknown field` to stderr and exits 1. Verify error starts with `Codex config: unknown field`.
  4. `TestCLITransportLong403AndReconnect`: helper emits repeated `Reconnecting... 1/3 (...)`, `error`, and `turn.failed` with long Chinese 403 explanation > 600 chars. Verify full message preserved (not truncated at 500 chars) and duplicate reconnect stripped.
  5. `TestCLITransportCancelAndTimeout`: helper sleeps 10s, verify `ctx` timeout cancels and returns `failed` with timeout error promptly (< 2s).

- [ ] **Step 2: Run tests to verify failure**

Run:
```bash
cd <repo-root> && go test ./internal/adapter/codex/...
```
Expected: FAIL.

- [ ] **Step 3: Implement `discover.go`, `cli_transport.go`, and `codex.go`**

- `discover.go`: `CodexHome()`, `DiscoverProfiles()`, `SelectProfiles(selection []string, all bool)`, `ResolveExecutable(command string)` (on Windows searches `PATH` for `codex.exe`, rejects `.cmd` shims, accepts explicit `.exe` path).
- `cli_transport.go`: implements `adapter.Transport` (`Name() == "cli"`), spawns `codex exec --json --ephemeral --skip-git-repo-check --sandbox read-only --color never --cd <tempdir> -c tools.web_search=false` + optional `--profile=<name>`, `--model`, `-c model_reasoning_effort=...`, `-`; pipes `challenge.Prompt` to stdin; streams/parses JSONL stdout and stderr; handles cancellation & timeout cleanly; cleans temp dir in `defer`; uses `adapter.FinalizeNumbers` and `report.RedactSecrets`.
- `codex.go`: `Adapter` implementing `adapter.Adapter` (`Name() == "codex"`, `DisplayName() == "Codex CLI"`), selects transport (`auto`/`cli`, rejects unknown transport with clear list).

- [ ] **Step 4: Run tests and commit**

Run:
```bash
cd <repo-root> && go test -v ./internal/adapter/codex/...
git add internal/adapter/codex
git commit -m "feat(codex): implement profile discovery, validation, and L1 codex exec transport"
```
Expected: PASS and clean commit.

---

### Task 6: Claude Code Adapter — Discovery, Validation & L1 `claude -p` Transport (`internal/adapter/claude`)

**Files:**
- Create: `internal/adapter/claude/discover.go`
- Create: `internal/adapter/claude/cli_transport.go`
- Create: `internal/adapter/claude/claude.go`
- Test: `internal/adapter/claude/claude_test.go`

- [ ] **Step 1: Write failing tests for Claude settings validation and `claude -p --output-format stream-json` parsing**

`internal/adapter/claude/claude_test.go`:
- Use Go `TestHelperProcess` pattern simulating `claude`.
- Tests:
  1. `TestValidateSettingsFiles`: valid JSON passes; missing file fails; invalid JSON fails; empty settings means default target.
  2. `TestCLITransportStreamingSuccess`: helper emits `{"type":"system","session_id":"sess-1"}`, incremental assistant message / stream chunks with numbers, and `{"type":"result","subtype":"success","is_error":false,"result":"1, 2, ..."}` (300 numbers). Verify `State == "complete"`, `Count == 300`, `FirstByteMs != nil`, `TransportSessionID == "sess-1"`, and args include `-p`, `--output-format`, `stream-json`, `--verbose`, `--no-session-persistence`, `--tools`, `""`.
  3. `TestCLITransportResultError`: helper emits `{"type":"result","is_error":true,"result":"API Error: 403 forbidden"}` and exits 1. Verify `State == "failed"` and error contains `API Error: 403 forbidden`.
  4. `TestCLITransportTimeout`: helper hangs, timeout triggers cleanly.

- [ ] **Step 2: Run tests to verify failure**

Run:
```bash
cd <repo-root> && go test ./internal/adapter/claude/...
```
Expected: FAIL.

- [ ] **Step 3: Implement `discover.go`, `cli_transport.go`, and `claude.go`**

- `discover.go`: `ResolveExecutable(command string)`, `BuildTargets(settingsPaths []string)` (validates each settings file exists and parses as JSON object; returns `default` target if none specified).
- `cli_transport.go`: spawns `claude -p --output-format stream-json --verbose --no-session-persistence --tools ""` + optional `--settings`, `--model`, `--effort`, `--bare`; reads stdout line by line with `bufio.Scanner` (large buffer 4 MB) to emit real-time `streaming` progress updates as assistant text arrives and record `FirstByteMs`; handles final `result` event, `is_error`, stderr fallback, timeout/cancel, secret redaction, and `adapter.FinalizeNumbers`.
- `claude.go`: `Adapter` implementing `adapter.Adapter` (`Name() == "claude"`, `DisplayName() == "Claude Code"`).

- [ ] **Step 4: Run tests and commit**

Run:
```bash
cd <repo-root> && go test -v ./internal/adapter/claude/...
git add internal/adapter/claude
git commit -m "feat(claude): implement settings discovery and L1 claude -p stream-json transport"
```
Expected: PASS and clean commit.

---

### Task 7: Detection Engine (`internal/engine`)

**Files:**
- Create: `internal/engine/runner.go`
- Test: `internal/engine/runner_test.go`

- [ ] **Step 1: Write failing tests for concurrent sampling, multi-target execution, and `lmfpd.Analyze` scoring**

`internal/engine/runner_test.go`:
- Define a mock `adapter.Adapter` that sleeps briefly, emits `waiting` → `streaming` → `complete` (or `failed`), and tracks max concurrent calls to verify `Parallel` is enforced.
- Load `lmfpd.Detector` using `<local-data-dir>` when available (or test `ScoreFunc` injection fallback so unit tests never depend on external dirs outside repo!). Specifically, give `Runner` a `Scorer` interface (`BuiltAt() string`, `Analyze(outputs []lmfpd.Output, strict bool) (*lmfpd.Analysis, error)`) which `*lmfpd.Detector` implements directly! That makes `internal/engine` 100% self-contained and fast to unit test!
- Tests:
  1. `TestRunEnforcesParallelLimitAndEmitsEvents`: `Count=3, Parallel=2`, verify max concurrency <= 2, `queued` emitted for all 3 indices before execution, `Analysis` populated on `TargetReport`.
  2. `TestRunSequentialTargetsAndPartialFailures`: 2 targets (target 1 succeeds, target 2 fails all samples); verify target 1 has `Analysis`, target 2 has merged `ErrorGroups` and non-empty `Error`, overall report preserves both.
  3. `TestRunCancelsOnContextCancel`: cancel `ctx` mid-flight, verify remaining queued samples settle as `cancelled` and `Run` returns promptly.

- [ ] **Step 2: Run tests to verify failure**

Run:
```bash
cd <repo-root> && go test ./internal/engine/...
```
Expected: FAIL.

- [ ] **Step 3: Implement `internal/engine/runner.go`**

- Define `Scorer` interface (`BuiltAt() string`, `Analyze([]lmfpd.Output, bool) (*lmfpd.Analysis, error)`).
- Define `Event` (`Kind`: `target_start`, `sample_update`, `target_done`, `run_done`; `TargetIndex`, `SampleIndex`, `Target`, `Sample`, `TargetReport`, `RunReport`).
- `RunConfig`: `Count` (1–3, default 3), `Parallel` (1–3, default 3, capped at `Count`), `SampleOptions`.
- `Runner.Run(ctx, adp, targets, cfg, onEvent) (*report.RunReport, error)`:
  - Calls `adp.Validate(ctx, targets, cfg.SampleOptions)` up front before spawning any sample.
  - Iterates targets sequentially; for each target calls `lmfpd.GenerateChallenges(cfg.Count)`, emits `queued` for all samples, spawns `parallel` worker goroutines consuming indices atomically, forwards updates through a serialized mutex callback to `onEvent`, handles `ctx.Done()` marking unstarted samples `cancelled`.
  - Computes `lmfpd.Output` list from samples, calls `scorer.Analyze(outputs, cfg.Strict)` (only when at least 1 valid output exists, otherwise leaves `Analysis` nil and records summary error), attaches `report.GroupSampleErrors(samples)`.

- [ ] **Step 4: Run tests and commit**

Run:
```bash
cd <repo-root> && go test -v ./internal/engine/...
git add internal/engine
git commit -m "feat(engine): add concurrent detection runner with Scorer interface and event stream"
```
Expected: PASS and clean commit.

---

### Task 8: Terminal UI — Bubble Tea v2 Dynamic Inline UI & Plain Fallback (`internal/ui`)

**Files:**
- Create: `internal/ui/styles.go`
- Create: `internal/ui/model.go`
- Create: `internal/ui/plain.go`
- Test: `internal/ui/model_test.go`

- [ ] **Step 1: Write failing tests for Bubble Tea v2 model (`D` toggle, quit keys) and plain output rendering**

`internal/ui/model_test.go`:
- Tests:
  1. `TestModelErrorDetailToggleWithoutRerun`: feed `EventMsg` with a completed target containing 3 failed samples with merged `ErrorGroups`. Verify initial `View().Content` shows compact single-line summary (`#1, #2, #3 · HTTP 403 Forbidden...`) and footer `D 展开详情 · Enter / Q 退出` without full raw text, and `View().AltScreen == false`. Send `tea.KeyPressMsg{Code: 'd', Text: "d"}`; verify `View().Content` now contains full raw detail lines and footer `D 收起详情`. Send `'d'` again; verify collapsed back.
  2. `TestModelAutoExitsWhenNoErrors`: when run finishes with zero errors/warnings needing inspection, model returns `tea.Quit` immediately so successful runs don't hang waiting for Enter.
  3. `TestModelQuitKeysOnErrorScreen`: send `enter`, `q`, `esc`, `ctrl+c` on error screen and verify `tea.Quit` command returned.
  4. `TestPlainRendererFormatsCandidatesAndErrors`: verify `RenderPlainReport` outputs target header, Top candidate + probability, bank `BuiltAt`, statistical disclaimer, and compact error summary.

- [ ] **Step 2: Run tests to verify failure**

Run:
```bash
cd <repo-root> && go test ./internal/ui/...
```
Expected: FAIL.

- [ ] **Step 3: Implement `styles.go`, `model.go`, and `plain.go`**

- `styles.go`: Lip Gloss v2 styles (`charm.land/lipgloss/v2`) — clean muted palette (title, success green, warning yellow, error red, dim metadata, subtle border/indent).
- `model.go`: Bubble Tea v2 (`charm.land/bubbletea/v2`) inline model (`v.AltScreen = false`):
  - Receives engine events via `EventMsg` channel subscription (`waitEventCmd`) and spinner tick (`tea.Tick`).
  - Live progress rows: `#1  ⠋ Streaming  188/312  (2.4s)` / `#2  ✓ Complete   305/305  (3.1s)` / `#3  × Failed     0/317    (0.4s)`.
  - On `run_done`: renders summary cards per target (Top 1 + probability or partial score + next candidates + warnings + bank `BuiltAt` + disclaimer); if any target has errors, stays open in inline mode with `D 展开详情 · Enter / Q 退出` (toggling `m.expanded` dynamically resizes Bubble Tea v2's inline view!); if no errors, quits cleanly after final render.
  - `Ctrl+C` during run cancels the detection `context.CancelFunc` cleanly.
- `plain.go`: `IsInteractive(f *os.File) bool` (using `golang.org/x/term.IsTerminal`), `RenderPlainReport(w io.Writer, r *report.RunReport, verbose bool)` for non-TTY / CI / piped execution.

- [ ] **Step 4: Run tests and commit**

Run:
```bash
cd <repo-root> && go test -v ./internal/ui/...
git add internal/ui
git commit -m "feat(ui): add Bubble Tea v2 dynamic inline UI with D-toggle error details and plain renderer"
```
Expected: PASS and clean commit.

---

### Task 9: Self-Updater (`internal/updater`)

**Files:**
- Create: `internal/updater/release.go`
- Create: `internal/updater/replace.go`
- Test: `internal/updater/updater_test.go`

- [ ] **Step 1: Write failing tests for SemVer check, SHA-256 verification, archive extraction, and atomic replacement**

`internal/updater/updater_test.go`:
- Tests:
  1. `TestCompareSemver`: `v0.1.0` < `v0.2.0`, `0.2.0` == `v0.2.0`, `v1.0.0` > `v0.9.9`, `dev` always upgradeable.
  2. `TestUpdateVerifiesSHA256AndReplacesBinary`: create temp dir containing fake current binary (`modelfp.exe` or `modelfp`); spin up `httptest.Server` serving GitHub Release JSON, valid `.zip` (for Windows) / `.tar.gz` (for Unix) containing new binary bytes, and matching `checksums.txt`. Run `ApplyUpdate`, verify current path now has new bytes (and on Windows `.old` backup created).
  3. `TestUpdateRejectsBadChecksum`: serve mismatched SHA-256 in `checksums.txt`, verify `ApplyUpdate` fails and leaves original binary untouched.
  4. `TestCleanupOldBinary`: create `modelfp.exe.old` next to binary path, call `CleanupOldBinary(execPath)`, verify `.old` removed silently.

- [ ] **Step 2: Run tests to verify failure**

Run:
```bash
cd <repo-root> && go test ./internal/updater/...
```
Expected: FAIL.

- [ ] **Step 3: Implement `release.go` and `replace.go`**

- `release.go`:
  - `DefaultRepo = "hunxuankai/modelfp"`
  - `CheckLatest(ctx, opts)` querying `https://api.github.com/repos/<repo>/releases/latest` (or overridden `APIBaseURL` for tests), selecting archive matching `modelfp_<ver>_<goos>_<goarch>.(zip|tar.gz)` and `checksums.txt`.
  - `DownloadAndVerify(ctx, client, assetURL, checksumURL, assetName, targetGOOS)` downloading archive + checksums, verifying SHA-256 strictly, extracting binary bytes from `.zip` or `.tar.gz`.
- `replace.go`:
  - `ReplaceExecutable(execPath string, newBytes []byte, goos string) error`: writes new binary to sibling temp file, chmod 0755 on non-Windows; on Windows renames `execPath -> execPath + ".old"` (removing stale `.old` first) then `tempPath -> execPath` (rolls back on error); on Unix atomically `os.Rename(tempPath, execPath)`.
  - `CleanupOldBinary(execPath string)`: best-effort `os.Remove(execPath + ".old")`.

- [ ] **Step 4: Run tests and commit**

Run:
```bash
cd <repo-root> && go test -v ./internal/updater/...
git add internal/updater
git commit -m "feat(updater): add GitHub Releases self-updater with SHA-256 verification and Windows .old replacement"
```
Expected: PASS and clean commit.

---

### Task 10: CLI Commands Assembly (`internal/cli` & `cmd/modelfp`)

**Files:**
- Create: `internal/cli/root.go`
- Create: `internal/cli/codex.go`
- Create: `internal/cli/claude.go`
- Create: `internal/cli/list.go`
- Create: `internal/cli/analyze.go`
- Create: `internal/cli/update.go`
- Create: `internal/cli/version.go`
- Modify: `cmd/modelfp/main.go`
- Test: `internal/cli/cli_test.go`

- [ ] **Step 1: Write failing tests for CLI routing, flags, `-L` discovery, `list`, `version`, and `analyze`**

`internal/cli/cli_test.go`:
- Tests:
  1. `TestRootShortcutListProfiles`: set `CODEX_HOME` to temp dir with `a.config.toml`, `b.config.toml`; execute root command with `["-L"]` and `["codex", "-L"]`; verify stdout lists `a` and `b` cleanly with exit code 0.
  2. `TestListCommandShowsAllAdapters`: verify `modelfp list` lists discovered Codex profiles and Claude default target.
  3. `TestCodexFlagValidation`: verify mutually exclusive / invalid flags (e.g. `-P a -A`, `--count 5`, unknown `--transport foo`) fail fast with helpful Chinese error messages.
  4. `TestVersionCommand`: prints version summary and cached bank info.
  5. `TestAnalyzeCommandWithSavedReport`: loads a saved JSON report and outputs JSON analysis when `--data-dir` or mock scorer is used.

- [ ] **Step 2: Run tests to verify failure**

Run:
```bash
cd <repo-root> && go test ./internal/cli/...
```
Expected: FAIL.

- [ ] **Step 3: Implement all CLI commands in `internal/cli/` and wire `cmd/modelfp/main.go`**

- `root.go`: constructs Cobra root command with Chinese help descriptions, registers `codex` and `claude` adapters into `adapter.Registry`, binds top-level shortcuts `-L`, `-P`, `-A` delegating directly to the Codex execution handler, defines shared `RunDetection(...)` helper that handles: loading `data.Manager`, calling `engine.Runner` with Bubble Tea v2 UI or Plain/JSON output, writing `-o` report file, waiting up to 5s for background data refresh (`mgr.WaitRefresh(5 * time.Second)`), and setting exit code (1 if all targets failed or cancelled).
- `codex.go`, `claude.go`, `list.go`, `analyze.go`, `update.go`, `version.go`: wire each command cleanly per spec §3.
- `cmd/modelfp/main.go`: calls `updater.CleanupOldBinary` on current executable at startup, sets up `signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)`, executes `cli.NewRootCmd().ExecuteContext(ctx)`.

- [ ] **Step 4: Run tests and commit**

Run:
```bash
cd <repo-root> && go test -v ./... && go vet ./...
git add internal/cli cmd/modelfp
git commit -m "feat(cli): assemble Cobra commands, Codex/Claude entrypoints, update, analyze, and list"
```
Expected: All unit tests and `go vet` pass cleanly.

---

### Task 11: Release Automation, Chinese README & Final Verification

**Files:**
- Create: `.goreleaser.yaml`
- Create: `.github/workflows/ci.yml`
- Create: `.github/workflows/release.yml`
- Create: `README.md`

- [ ] **Step 1: Add `.goreleaser.yaml` and GitHub Actions workflows**

- `.goreleaser.yaml`: builds `cmd/modelfp` with `CGO_ENABLED=0` for `windows/darwin/linux` (`amd64`, `arm64`), injects `ldflags` for `internal/version.{Version,Commit,Date}`, archives `.zip` on Windows and `.tar.gz` on Unix matching `modelfp_<ver>_<os>_<arch>.(zip|tar.gz)` (exact match to `internal/updater/release.go`!), generates `checksums.txt`.
- `.github/workflows/ci.yml`: runs `go vet ./...` and `go test ./...` on push/PR (Ubuntu + Windows).
- `.github/workflows/release.yml`: runs GoReleaser on `v*` tag push.

- [ ] **Step 2: Write concise, human-friendly Chinese `README.md`**

Follow exact human reading order requested by the user:
1. 标题与一句话简介（明确写出 `modelfp` = **Model Fingerprint**，中文名：**模型指纹检测工具**）
2. 安装（Releases 下载单文件，免运行环境）
3. 快速上手（最常用的 5 条命令：Codex `-L`/`-P`/`-A`、Claude Code、`update`）
4. 常用能力（按 `D` 展开报错详情、批量对比、`--json` 与离线重算、插件扩展架构）
5. 自动更新说明（指纹库 6 小时后台静默更新 + `modelfp update` 一键同步更新程序与指纹库）
6. 注意事项与致谢（统计推断声明 + 致谢 `Ikaleio/dubias` 与 `lmfpd` SDK + MIT License）

- [ ] **Step 3: Full verification & real read-only smoke test (zero LLM API calls)**

Run:
```bash
cd <repo-root>
go test -v ./...
go vet ./...
go build -o modelfp.exe ./cmd/modelfp
./modelfp.exe version
./modelfp.exe codex -L
./modelfp.exe list
./modelfp.exe --help
rm -f modelfp.exe
```
Expected:
- All tests PASS, `go vet` zero issues.
- `./modelfp.exe codex -L` lists the user's real local Codex profiles without making any API request.
- `./modelfp.exe list` lists both Codex profiles and Claude Code cleanly.

- [ ] **Step 4: Commit release files & README**

Run:
```bash
cd <repo-root>
git add .goreleaser.yaml .github/workflows/ README.md
git commit -m "docs: add Chinese README, GoReleaser config, and GitHub Actions workflows"
```
Expected: Clean commit, clean `git status`. (Publishing via `gh repo create` happens only after user confirms final review!)

