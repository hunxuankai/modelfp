package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/hunxuankai/modelfp/internal/adapter"
	"github.com/hunxuankai/modelfp/internal/adapter/claude"
	"github.com/hunxuankai/modelfp/internal/adapter/codex"
	"github.com/hunxuankai/modelfp/internal/cli"
	"github.com/hunxuankai/modelfp/internal/data"
	"github.com/hunxuankai/modelfp/internal/engine"
	"github.com/hunxuankai/modelfp/internal/report"
	"github.com/hunxuankai/modelfp/internal/updater"
)

type stubScorer struct {
	builtAt  string
	analysis *lmfpd.Analysis
	err      error
}

func (s *stubScorer) BuiltAt() string {
	return s.builtAt
}

func (s *stubScorer) Analyze(_ []lmfpd.Output, _ bool) (*lmfpd.Analysis, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.analysis, nil
}

type stubAdapter struct {
	name        string
	displayName string
	targets     []adapter.Target
	validateErr error
	runFn       func(ctx context.Context, target adapter.Target, challenge lmfpd.Challenge, opts adapter.SampleOptions, onUpdate func(adapter.SampleProgress)) adapter.SampleProgress
}

func (a *stubAdapter) Name() string        { return a.name }
func (a *stubAdapter) DisplayName() string { return a.displayName }
func (a *stubAdapter) Discover(_ context.Context) ([]adapter.Target, error) {
	return a.targets, nil
}
func (a *stubAdapter) Validate(_ context.Context, _ []adapter.Target, _ adapter.SampleOptions) error {
	return a.validateErr
}
func (a *stubAdapter) Transports() []string { return []string{"cli"} }
func (a *stubAdapter) RunSample(ctx context.Context, target adapter.Target, challenge lmfpd.Challenge, opts adapter.SampleOptions, onUpdate func(adapter.SampleProgress)) adapter.SampleProgress {
	if a.runFn != nil {
		return a.runFn(ctx, target, challenge, opts, onUpdate)
	}
	return adapter.SampleProgress{
		State:         "failed",
		ExpectedCount: challenge.ExpectedCount,
		Error:         "stub failure",
		Transport:     "cli",
	}
}

func executeCLI(t *testing.T, app *cli.App, args ...string) (string, string, error) {
	t.Helper()
	cmd := cli.NewRootCmd(app)
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(context.Background())
	return stdout.String(), stderr.String(), err
}

func newTestApp(t *testing.T) *cli.App {
	t.Helper()
	reg := adapter.NewRegistry()
	_ = reg.Register(codex.New(""))
	_ = reg.Register(claude.New(""))
	cachePath := filepath.Join(t.TempDir(), "data.bin")
	return &cli.App{
		Registry: reg,
		DataManager: func(dataDir string) *data.Manager {
			mgr := data.NewManager(dataDir)
			mgr.CachePath = cachePath
			return mgr
		},
		ScorerLoad: func(_ context.Context, _ string) (engine.Scorer, func(), error) {
			return nil, nil, errors.New("unexpected scorer load in test")
		},
		UpdaterOpts: func() updater.Options {
			return updater.Options{CurrentVersion: "0.1.0"}
		},
		IsTTY: func() bool { return false },
	}
}

func setupTempCodexHome(t *testing.T, profiles ...string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	for _, p := range profiles {
		path := filepath.Join(dir, p+".config.toml")
		if err := os.WriteFile(path, []byte("model = \"gpt-5\"\n"), 0o644); err != nil {
			t.Fatalf("write profile %s: %v", p, err)
		}
	}
	return dir
}

func TestRootAndCodexListProfiles(t *testing.T) {
	setupTempCodexHome(t, "zebra", "alpha", "middle_1")
	app := newTestApp(t)

	// Root shortcut -L
	out, _, err := executeCLI(t, app, "-L")
	if err != nil {
		t.Fatalf("modelfp -L failed: %v", err)
	}
	gotLines := strings.Split(strings.TrimSpace(out), "\n")
	want := []string{"alpha", "middle_1", "zebra"}
	if !reflect.DeepEqual(gotLines, want) {
		t.Fatalf("modelfp -L output = %v, want %v", gotLines, want)
	}

	// Subcommand codex -L
	out2, _, err := executeCLI(t, app, "codex", "-L")
	if err != nil {
		t.Fatalf("modelfp codex -L failed: %v", err)
	}
	if out2 != out {
		t.Fatalf("modelfp codex -L output = %q, want %q", out2, out)
	}

	// JSON output via codex -L --json
	jsonOut, _, err := executeCLI(t, app, "codex", "-L", "--json")
	if err != nil {
		t.Fatalf("modelfp codex -L --json failed: %v", err)
	}
	var parsed []string
	if err := json.Unmarshal([]byte(jsonOut), &parsed); err != nil {
		t.Fatalf("unmarshal json: %v\nraw: %s", err, jsonOut)
	}
	if !reflect.DeepEqual(parsed, want) {
		t.Fatalf("codex -L --json = %v, want %v", parsed, want)
	}

	// Root shortcut -L --json
	rootJSON, _, err := executeCLI(t, app, "-L", "--json")
	if err != nil {
		t.Fatalf("modelfp -L --json failed: %v", err)
	}
	var rootParsed []string
	if err := json.Unmarshal([]byte(rootJSON), &rootParsed); err != nil {
		t.Fatalf("unmarshal root json: %v", err)
	}
	if !reflect.DeepEqual(rootParsed, want) {
		t.Fatalf("-L --json = %v, want %v", rootParsed, want)
	}
}

func TestListCommandShowsCodexAndClaude(t *testing.T) {
	setupTempCodexHome(t, "work", "personal")
	app := newTestApp(t)

	// Plain output
	out, _, err := executeCLI(t, app, "list")
	if err != nil {
		t.Fatalf("modelfp list failed: %v", err)
	}
	for _, substr := range []string{"Codex CLI", "personal", "work", "Claude Code", "default"} {
		if !strings.Contains(out, substr) {
			t.Errorf("modelfp list output missing %q:\n%s", substr, out)
		}
	}

	// JSON output
	jsonOut, _, err := executeCLI(t, app, "list", "--json")
	if err != nil {
		t.Fatalf("modelfp list --json failed: %v", err)
	}
	var entries []struct {
		Tool        string `json:"tool"`
		DisplayName string `json:"display_name"`
		Targets     []struct {
			Tool string `json:"tool"`
			Name string `json:"name"`
		} `json:"targets"`
	}
	if err := json.Unmarshal([]byte(jsonOut), &entries); err != nil {
		t.Fatalf("unmarshal list --json: %v\nraw: %s", err, jsonOut)
	}
	tools := make(map[string][]string)
	for _, e := range entries {
		for _, tgt := range e.Targets {
			tools[e.Tool] = append(tools[e.Tool], tgt.Name)
		}
	}
	if !reflect.DeepEqual(tools["codex"], []string{"personal", "work"}) {
		t.Errorf("list --json codex targets = %v, want [personal work]", tools["codex"])
	}
	if !reflect.DeepEqual(tools["claude"], []string{"default"}) {
		t.Errorf("list --json claude targets = %v, want [default]", tools["claude"])
	}
}

func TestCodexFlagConflictsAndValidation(t *testing.T) {
	setupTempCodexHome(t, "a")
	app := newTestApp(t)

	cases := []struct {
		name string
		args []string
	}{
		{name: "codex -P and -A conflict", args: []string{"codex", "-P", "a", "-A"}},
		{name: "codex -L and -P conflict", args: []string{"codex", "-L", "-P", "a"}},
		{name: "codex -L and -A conflict", args: []string{"codex", "-L", "-A"}},
		{name: "root -P and -A conflict", args: []string{"-P", "a", "-A"}},
		{name: "root -L and -P conflict", args: []string{"-L", "-P", "a"}},
		{name: "invalid count 5", args: []string{"codex", "-P", "a", "--count", "5"}},
		{name: "strict with count 2", args: []string{"codex", "-P", "a", "--count", "2", "--strict"}},
		{name: "unknown transport foo", args: []string{"codex", "-P", "a", "--transport", "foo"}},
		{name: "missing profile", args: []string{"codex", "-P", "nonexistent"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := executeCLI(t, app, tc.args...)
			if err == nil {
				t.Fatalf("expected error for args %v, got nil", tc.args)
			}
			if strings.Contains(err.Error(), "unexpected scorer load") {
				t.Fatalf("validation should fail before loading scorer, got: %v", err)
			}
		})
	}
}

func TestVersionCommand(t *testing.T) {
	app := newTestApp(t)

	out, _, err := executeCLI(t, app, "version")
	if err != nil {
		t.Fatalf("modelfp version failed: %v", err)
	}
	if !strings.Contains(out, "modelfp dev") {
		t.Errorf("expected version output to contain %q, got:\n%s", "modelfp dev", out)
	}
	if !strings.Contains(out, "未缓存") {
		t.Errorf("expected uncached bank notice in output, got:\n%s", out)
	}
}

func TestAnalyzeCommandWithSavedReport(t *testing.T) {
	dir := t.TempDir()
	reportPath := filepath.Join(dir, "saved.json")
	outPath := filepath.Join(dir, "reanalyzed.json")

	orig := &report.RunReport{
		SchemaVersion: report.SchemaVersion,
		CreatedAt:     "2026-12-10T00:00:00Z",
		BuiltAt:       "2026-12-01T00:00:00Z",
		Targets: []report.TargetReport{
			{
				Tool:      "codex",
				Name:      "work",
				Profile:   "work",
				Transport: "cli",
				Samples: []report.SampleReport{
					{
						Index:         1,
						State:         "complete",
						Text:          "1, 2, 3, 4, 5",
						Count:         5,
						ExpectedCount: 100,
					},
				},
			},
		},
	}
	if err := report.Save(reportPath, orig); err != nil {
		t.Fatalf("save fixture report: %v", err)
	}

	prob := 0.942
	app := newTestApp(t)
	app.ScorerLoad = func(_ context.Context, _ string) (engine.Scorer, func(), error) {
		return &stubScorer{
			builtAt: "2026-12-15T12:00:00Z",
			analysis: &lmfpd.Analysis{
				Decision:       "scored",
				Prediction:     "gpt-5",
				PredictionName: "GPT-5",
				Probability:    &prob,
				Results: []lmfpd.AnalysisResult{
					{Model: "gpt-5", DisplayName: "GPT-5", Probability: &prob},
				},
			},
		}, func() {}, nil
	}

	out, _, err := executeCLI(t, app, "analyze", reportPath, "--json", "-o", outPath)
	if err != nil {
		t.Fatalf("modelfp analyze failed: %v", err)
	}

	var got report.RunReport
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal analyze output: %v\nraw: %s", err, out)
	}
	if got.BuiltAt != "2026-12-15T12:00:00Z" {
		t.Errorf("got BuiltAt = %q, want %q", got.BuiltAt, "2026-12-15T12:00:00Z")
	}
	if len(got.Targets) != 1 || got.Targets[0].Analysis == nil {
		t.Fatalf("expected 1 analyzed target, got %+v", got.Targets)
	}
	if got.Targets[0].Analysis.PredictionName != "GPT-5" {
		t.Errorf("got prediction = %q, want %q", got.Targets[0].Analysis.PredictionName, "GPT-5")
	}

	savedBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("expected -o file to be written: %v", err)
	}
	if !strings.Contains(string(savedBytes), "2026-12-15T12:00:00Z") {
		t.Errorf("saved report missing updated built_at:\n%s", string(savedBytes))
	}
}

func TestUpdateCheckCommand(t *testing.T) {
	dataSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/bundle.json" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"built_at": "2026-12-15T08:00:00Z",
			"schema": "lmfpd-data-v1",
			"detector_schema": "shared-detector-v2",
			"files": {
				"shared_detector.bin": {
					"parts": ["part0"],
					"sha256": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
				}
			}
		}`))
	}))
	defer dataSrv.Close()

	t.Run("no releases published yet (404)", func(t *testing.T) {
		ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.NotFound(w, nil)
		}))
		defer ghSrv.Close()

		app := newTestApp(t)
		cachePath := filepath.Join(t.TempDir(), "data.bin")
		app.DataManager = func(dataDir string) *data.Manager {
			mgr := data.NewManager(dataDir)
			mgr.Sources = []string{dataSrv.URL + "/"}
			mgr.CachePath = cachePath
			mgr.HTTPClient = dataSrv.Client()
			return mgr
		}
		app.UpdaterOpts = func() updater.Options {
			return updater.Options{
				Repo:           "hunxuankai/modelfp",
				APIBaseURL:     ghSrv.URL,
				CurrentVersion: "0.1.0",
				HTTPClient:     ghSrv.Client(),
			}
		}

		out, _, err := executeCLI(t, app, "update", "--check")
		if err != nil {
			t.Fatalf("update --check with 404 release failed: %v", err)
		}
		if !strings.Contains(out, "指纹库有更新") || !strings.Contains(out, "2026-12-15T08:00:00Z") {
			t.Errorf("expected data update notice, got:\n%s", out)
		}
		if !strings.Contains(out, "暂未发布任何正式版本") {
			t.Errorf("expected graceful no-releases notice, got:\n%s", out)
		}
	})

	t.Run("newer release available", func(t *testing.T) {
		ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/repos/hunxuankai/modelfp/releases/latest" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"tag_name": "v0.2.0",
				"html_url": "https://github.com/hunxuankai/modelfp/releases/tag/v0.2.0",
				"assets": []
			}`))
		}))
		defer ghSrv.Close()

		app := newTestApp(t)
		cachePath := filepath.Join(t.TempDir(), "data.bin")
		app.DataManager = func(dataDir string) *data.Manager {
			mgr := data.NewManager(dataDir)
			mgr.Sources = []string{dataSrv.URL + "/"}
			mgr.CachePath = cachePath
			mgr.HTTPClient = dataSrv.Client()
			return mgr
		}
		app.UpdaterOpts = func() updater.Options {
			return updater.Options{
				Repo:           "hunxuankai/modelfp",
				APIBaseURL:     ghSrv.URL,
				CurrentVersion: "0.1.0",
				HTTPClient:     ghSrv.Client(),
			}
		}

		out, _, err := executeCLI(t, app, "update", "--check")
		if err != nil {
			t.Fatalf("update --check with newer release failed: %v", err)
		}
		if !strings.Contains(out, "v0.2.0") {
			t.Errorf("expected new release v0.2.0 in output, got:\n%s", out)
		}
	})

	t.Run("unknown flag --data-dir is rejected", func(t *testing.T) {
		app := newTestApp(t)
		_, _, err := executeCLI(t, app, "update", "--data-dir", "/tmp")
		if err == nil {
			t.Fatalf("expected error for unknown flag --data-dir, got nil")
		}
		if !strings.Contains(err.Error(), "unknown flag") || !strings.Contains(err.Error(), "--data-dir") {
			t.Fatalf("expected unknown flag error for --data-dir, got: %v", err)
		}
	})
}

func TestRootHelpWhenNoArgs(t *testing.T) {
	app := newTestApp(t)

	out, _, err := executeCLI(t, app)
	if err != nil {
		t.Fatalf("modelfp with no args returned error: %v", err)
	}
	for _, expected := range []string{"modelfp", "codex", "claude", "list", "analyze", "update", "version"} {
		if !strings.Contains(out, expected) {
			t.Errorf("root help missing %q:\n%s", expected, out)
		}
	}
}

func TestDetectionJSONAndExitCodeSemantics(t *testing.T) {
	t.Run("all targets failed returns ExitError code 1 without duplicate error text", func(t *testing.T) {
		reg := adapter.NewRegistry()
		_ = reg.Register(&stubAdapter{
			name:        "claude",
			displayName: "Claude Code",
			runFn: func(_ context.Context, _ adapter.Target, ch lmfpd.Challenge, _ adapter.SampleOptions, _ func(adapter.SampleProgress)) adapter.SampleProgress {
				return adapter.SampleProgress{
					State:         "failed",
					ExpectedCount: ch.ExpectedCount,
					Error:         "HTTP 403 Forbidden",
					Transport:     "cli",
				}
			},
		})
		app := &cli.App{
			Registry: reg,
			ScorerLoad: func(_ context.Context, _ string) (engine.Scorer, func(), error) {
				return &stubScorer{builtAt: "2026-12-15T00:00:00Z"}, func() {}, nil
			},
			IsTTY: func() bool { return false },
		}

		out, _, err := executeCLI(t, app, "claude", "--count", "1", "--json")
		var exitErr *cli.ExitError
		if !errors.As(err, &exitErr) || exitErr.Code != 1 {
			t.Fatalf("expected *cli.ExitError{Code: 1}, got %v", err)
		}
		if exitErr.Message != "" {
			t.Errorf("expected empty ExitError.Message since output was already rendered, got %q", exitErr.Message)
		}
		var rep report.RunReport
		if err := json.Unmarshal([]byte(out), &rep); err != nil {
			t.Fatalf("unmarshal json report: %v\nraw: %s", err, out)
		}
		if len(rep.Targets) != 1 || rep.Targets[0].Error == "" {
			t.Errorf("expected 1 failed target in JSON report, got %+v", rep.Targets)
		}
	})

	t.Run("successful detection writes JSON and returns nil", func(t *testing.T) {
		prob := 0.88
		reg := adapter.NewRegistry()
		_ = reg.Register(&stubAdapter{
			name:        "claude",
			displayName: "Claude Code",
			runFn: func(_ context.Context, _ adapter.Target, ch lmfpd.Challenge, _ adapter.SampleOptions, _ func(adapter.SampleProgress)) adapter.SampleProgress {
				return adapter.SampleProgress{
					State:         "complete",
					Text:          "1, 2, 3",
					Count:         ch.ExpectedCount,
					ExpectedCount: ch.ExpectedCount,
					Transport:     "cli",
				}
			},
		})
		app := &cli.App{
			Registry: reg,
			ScorerLoad: func(_ context.Context, _ string) (engine.Scorer, func(), error) {
				return &stubScorer{
					builtAt: "2026-12-15T00:00:00Z",
					analysis: &lmfpd.Analysis{
						Decision:       "scored",
						Prediction:     "claude-sonnet-4.5",
						PredictionName: "Claude Sonnet 4.5",
						Probability:    &prob,
					},
				}, func() {}, nil
			},
			IsTTY: func() bool { return false },
		}

		out, _, err := executeCLI(t, app, "claude", "--count", "1", "--bare", "--json")
		if err != nil {
			t.Fatalf("expected nil error, got %v", err)
		}
		var rep report.RunReport
		if err := json.Unmarshal([]byte(out), &rep); err != nil {
			t.Fatalf("unmarshal json report: %v", err)
		}
		if len(rep.Targets) != 1 || rep.Targets[0].Analysis == nil || rep.Targets[0].Analysis.PredictionName != "Claude Sonnet 4.5" {
			t.Errorf("unexpected report: %+v", rep)
		}
	})

	t.Run("multi-target with target 1 scored and target 2 cancelled sample returns ExitError code 1", func(t *testing.T) {
		setupTempCodexHome(t, "first", "second")
		prob := 0.92
		reg := adapter.NewRegistry()
		_ = reg.Register(&stubAdapter{
			name:        "codex",
			displayName: "Codex CLI",
			runFn: func(_ context.Context, target adapter.Target, ch lmfpd.Challenge, _ adapter.SampleOptions, _ func(adapter.SampleProgress)) adapter.SampleProgress {
				if target.Profile == "first" {
					return adapter.SampleProgress{
						State:         "complete",
						Text:          "1, 2, 3",
						Count:         ch.ExpectedCount,
						ExpectedCount: ch.ExpectedCount,
						Transport:     "cli",
					}
				}
				return adapter.SampleProgress{
					State:         "cancelled",
					ExpectedCount: ch.ExpectedCount,
					Error:         "Cancelled.",
					Transport:     "cli",
				}
			},
		})
		app := &cli.App{
			Registry: reg,
			ScorerLoad: func(_ context.Context, _ string) (engine.Scorer, func(), error) {
				return &stubScorer{
					builtAt: "2026-12-15T00:00:00Z",
					analysis: &lmfpd.Analysis{
						Decision:       "scored",
						Prediction:     "gpt-5",
						PredictionName: "GPT-5",
						Probability:    &prob,
					},
				}, func() {}, nil
			},
			IsTTY: func() bool { return false },
		}

		out, _, err := executeCLI(t, app, "codex", "-P", "first,second", "--count", "1", "--json")
		var exitErr *cli.ExitError
		if !errors.As(err, &exitErr) || exitErr.Code != 1 {
			t.Fatalf("expected *cli.ExitError{Code: 1}, got %v", err)
		}
		var rep report.RunReport
		if err := json.Unmarshal([]byte(out), &rep); err != nil {
			t.Fatalf("unmarshal json report: %v\nraw: %s", err, out)
		}
		if len(rep.Targets) != 2 {
			t.Fatalf("expected 2 targets in report, got %d", len(rep.Targets))
		}
		if rep.Targets[0].Analysis == nil {
			t.Errorf("expected target 1 to be scored, got %+v", rep.Targets[0])
		}
		if len(rep.Targets[1].Samples) != 1 || rep.Targets[1].Samples[0].State != "cancelled" {
			t.Errorf("expected target 2 sample to be cancelled, got %+v", rep.Targets[1].Samples)
		}
	})

	t.Run("multi-target with target 1 scored and ctx cancelled during target 2 returns ExitError code 1", func(t *testing.T) {
		setupTempCodexHome(t, "first", "second")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		prob := 0.92
		reg := adapter.NewRegistry()
		_ = reg.Register(&stubAdapter{
			name:        "codex",
			displayName: "Codex CLI",
			runFn: func(_ context.Context, target adapter.Target, ch lmfpd.Challenge, _ adapter.SampleOptions, _ func(adapter.SampleProgress)) adapter.SampleProgress {
				if target.Profile == "first" {
					return adapter.SampleProgress{
						State:         "complete",
						Text:          "1, 2, 3",
						Count:         ch.ExpectedCount,
						ExpectedCount: ch.ExpectedCount,
						Transport:     "cli",
					}
				}
				cancel()
				return adapter.SampleProgress{
					State:         "cancelled",
					ExpectedCount: ch.ExpectedCount,
					Error:         "Cancelled.",
					Transport:     "cli",
				}
			},
		})
		app := &cli.App{
			Registry: reg,
			ScorerLoad: func(_ context.Context, _ string) (engine.Scorer, func(), error) {
				return &stubScorer{
					builtAt: "2026-12-15T00:00:00Z",
					analysis: &lmfpd.Analysis{
						Decision:       "scored",
						Prediction:     "gpt-5",
						PredictionName: "GPT-5",
						Probability:    &prob,
					},
				}, func() {}, nil
			},
			IsTTY: func() bool { return false },
		}

		cmd := cli.NewRootCmd(app)
		var stdout, stderr bytes.Buffer
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		cmd.SetArgs([]string{"codex", "-P", "first,second", "--count", "1", "--json"})
		err := cmd.ExecuteContext(ctx)

		var exitErr *cli.ExitError
		if !errors.As(err, &exitErr) || exitErr.Code != 1 {
			t.Fatalf("expected *cli.ExitError{Code: 1}, got %v", err)
		}
		var rep report.RunReport
		if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
			t.Fatalf("unmarshal json report: %v\nraw: %s", err, stdout.String())
		}
		if len(rep.Targets) != 2 || rep.Targets[0].Analysis == nil {
			t.Errorf("expected target 1 scored and target 2 present, got %+v", rep.Targets)
		}
	})
}

func TestRootCodexShortcutAndClaudeSettingsForwarding(t *testing.T) {
	setupTempCodexHome(t, "my-provider")

	t.Run("root -P forwards model, effort, codex-bin, and targets", func(t *testing.T) {
		var gotOpts adapter.SampleOptions
		var gotTarget adapter.Target
		prob := 0.91
		reg := adapter.NewRegistry()
		_ = reg.Register(&stubAdapter{
			name:        "codex",
			displayName: "Codex CLI",
			runFn: func(_ context.Context, target adapter.Target, ch lmfpd.Challenge, opts adapter.SampleOptions, _ func(adapter.SampleProgress)) adapter.SampleProgress {
				gotTarget = target
				gotOpts = opts
				return adapter.SampleProgress{
					State:         "complete",
					Text:          "1, 2, 3",
					Count:         ch.ExpectedCount,
					ExpectedCount: ch.ExpectedCount,
					Transport:     "cli",
				}
			},
		})
		app := &cli.App{
			Registry: reg,
			ScorerLoad: func(_ context.Context, _ string) (engine.Scorer, func(), error) {
				return &stubScorer{
					builtAt: "2026-12-15T00:00:00Z",
					analysis: &lmfpd.Analysis{
						Decision:       "scored",
						Prediction:     "gpt-6.2-sol",
						PredictionName: "GPT-6.2 Sol",
						Probability:    &prob,
					},
				}, func() {}, nil
			},
			IsTTY: func() bool { return false },
		}

		out, _, err := executeCLI(t, app, "-P", "my-provider", "-m", "gpt-6.2-sol", "-e", "high", "--codex-bin", "/custom/codex", "-c", "1", "--json")
		if err != nil {
			t.Fatalf("root -P failed: %v", err)
		}
		if gotTarget.Profile != "my-provider" || gotTarget.Tool != "codex" {
			t.Errorf("unexpected target: %+v", gotTarget)
		}
		if gotOpts.Model != "gpt-6.2-sol" || gotOpts.Effort != "high" || gotOpts.Extra["codex_bin"] != "/custom/codex" {
			t.Errorf("unexpected opts forwarded: %+v", gotOpts)
		}
		if !strings.Contains(out, "GPT-6.2 Sol") {
			t.Errorf("expected prediction in JSON output:\n%s", out)
		}
	})

	t.Run("claude -S comma-separated settings with --bare and --claude-bin", func(t *testing.T) {
		dir := t.TempDir()
		s1 := filepath.Join(dir, "work.json")
		s2 := filepath.Join(dir, "personal.json")
		if err := os.WriteFile(s1, []byte(`{"env":{}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(s2, []byte(`{"env":{}}`), 0o644); err != nil {
			t.Fatal(err)
		}

		var seenTargets []string
		var gotOpts adapter.SampleOptions
		prob := 0.87
		reg := adapter.NewRegistry()
		_ = reg.Register(&stubAdapter{
			name:        "claude",
			displayName: "Claude Code",
			runFn: func(_ context.Context, target adapter.Target, ch lmfpd.Challenge, opts adapter.SampleOptions, _ func(adapter.SampleProgress)) adapter.SampleProgress {
				seenTargets = append(seenTargets, target.Name)
				gotOpts = opts
				return adapter.SampleProgress{
					State:         "complete",
					Text:          "1, 2, 3",
					Count:         ch.ExpectedCount,
					ExpectedCount: ch.ExpectedCount,
					Transport:     "cli",
				}
			},
		})
		app := &cli.App{
			Registry: reg,
			ScorerLoad: func(_ context.Context, _ string) (engine.Scorer, func(), error) {
				return &stubScorer{
					builtAt: "2026-12-15T00:00:00Z",
					analysis: &lmfpd.Analysis{
						Decision:       "scored",
						Prediction:     "claude-opus-4.5",
						PredictionName: "Claude Opus 4.5",
						Probability:    &prob,
					},
				}, func() {}, nil
			},
			IsTTY: func() bool { return false },
		}

		_, _, err := executeCLI(t, app, "claude", "-S", s1+","+s2, "--bare", "--claude-bin", "/custom/claude", "-c", "1")
		if err != nil {
			t.Fatalf("claude -S failed: %v", err)
		}
		if !reflect.DeepEqual(seenTargets, []string{"work.json", "personal.json"}) {
			t.Errorf("seenTargets = %v, want [work.json personal.json]", seenTargets)
		}
		if gotOpts.Extra["bare"] != "true" || gotOpts.Extra["claude_bin"] != "/custom/claude" {
			t.Errorf("unexpected extra opts: %+v", gotOpts.Extra)
		}
	})

	t.Run("empty CODEX_HOME -L --json returns [] not null", func(t *testing.T) {
		setupTempCodexHome(t)
		app := newTestApp(t)
		out, _, err := executeCLI(t, app, "codex", "-L", "--json")
		if err != nil {
			t.Fatalf("codex -L --json failed: %v", err)
		}
		if strings.TrimSpace(out) != "[]" {
			t.Fatalf("expected [], got %q", strings.TrimSpace(out))
		}
	})
}

