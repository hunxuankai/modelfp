package engine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/hunxuankai/modelfp/internal/adapter"
	"github.com/hunxuankai/modelfp/internal/report"
)

type stubScorer struct {
	builtAt string
	mu      sync.Mutex
	calls   []analyzeCall
	fn      func(outputs []lmfpd.Output, strict bool) (*lmfpd.Analysis, error)
}

type analyzeCall struct {
	outputs []lmfpd.Output
	strict  bool
}

func (s *stubScorer) BuiltAt() string {
	return s.builtAt
}

func (s *stubScorer) Analyze(outputs []lmfpd.Output, strict bool) (*lmfpd.Analysis, error) {
	s.mu.Lock()
	copied := make([]lmfpd.Output, len(outputs))
	copy(copied, outputs)
	s.calls = append(s.calls, analyzeCall{outputs: copied, strict: strict})
	fn := s.fn
	s.mu.Unlock()

	if fn != nil {
		return fn(outputs, strict)
	}
	return &lmfpd.Analysis{
		Decision:       "scored",
		Prediction:     "gpt-5.4",
		PredictionName: "GPT-5.4",
		UsedOutputs:    len(outputs),
	}, nil
}

func (s *stubScorer) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

type mockAdapter struct {
	name       string
	validateFn func(ctx context.Context, targets []adapter.Target, opts adapter.SampleOptions) error
	runFn      func(ctx context.Context, target adapter.Target, challenge lmfpd.Challenge, opts adapter.SampleOptions, onUpdate func(adapter.SampleProgress)) adapter.SampleProgress

	validateCalls atomic.Int32
	runCalls      atomic.Int32
}

func (m *mockAdapter) Name() string {
	if m.name != "" {
		return m.name
	}
	return "mock"
}

func (m *mockAdapter) DisplayName() string {
	return "Mock CLI"
}

func (m *mockAdapter) Discover(ctx context.Context) ([]adapter.Target, error) {
	return nil, nil
}

func (m *mockAdapter) Validate(ctx context.Context, targets []adapter.Target, opts adapter.SampleOptions) error {
	m.validateCalls.Add(1)
	if m.validateFn != nil {
		return m.validateFn(ctx, targets, opts)
	}
	return nil
}

func (m *mockAdapter) Transports() []string {
	return []string{"cli"}
}

func (m *mockAdapter) RunSample(
	ctx context.Context,
	target adapter.Target,
	challenge lmfpd.Challenge,
	opts adapter.SampleOptions,
	onUpdate func(adapter.SampleProgress),
) adapter.SampleProgress {
	m.runCalls.Add(1)
	if m.runFn != nil {
		return m.runFn(ctx, target, challenge, opts, onUpdate)
	}
	return adapter.SampleProgress{
		State:         "complete",
		Text:          "1, 2, 3",
		Count:         challenge.ExpectedCount,
		ExpectedCount: challenge.ExpectedCount,
		Transport:     "cli",
	}
}

func fixedChallenges(count int) ([]lmfpd.Challenge, error) {
	out := make([]lmfpd.Challenge, count)
	for i := 0; i < count; i++ {
		out[i] = lmfpd.Challenge{
			ID:            fmt.Sprintf("ch-%d", i+1),
			ExpectedCount: 100 + i*10,
			Prompt:        fmt.Sprintf("prompt-%d", i+1),
		}
	}
	return out, nil
}

func TestValidateRunConfig(t *testing.T) {
	tests := []struct {
		name    string
		in      RunConfig
		want    RunConfig
		wantErr string
	}{
		{
			name: "zero values default to 3",
			in:   RunConfig{},
			want: RunConfig{Count: 3, Parallel: 3},
		},
		{
			name: "default parallel capped at count",
			in:   RunConfig{Count: 2},
			want: RunConfig{Count: 2, Parallel: 2},
		},
		{
			name: "explicit parallel capped at count",
			in:   RunConfig{Count: 1, Parallel: 3},
			want: RunConfig{Count: 1, Parallel: 1},
		},
		{
			name: "strict allowed with count 3",
			in:   RunConfig{Count: 3, Parallel: 2, Options: adapter.SampleOptions{Strict: true}},
			want: RunConfig{Count: 3, Parallel: 2, Options: adapter.SampleOptions{Strict: true}},
		},
		{
			name: "strict allowed when count defaults to 3",
			in:   RunConfig{Options: adapter.SampleOptions{Strict: true}},
			want: RunConfig{Count: 3, Parallel: 3, Options: adapter.SampleOptions{Strict: true}},
		},
		{
			name:    "strict rejected when count is not 3",
			in:      RunConfig{Count: 2, Parallel: 2, Options: adapter.SampleOptions{Strict: true}},
			wantErr: "--strict requires --count 3.",
		},
		{
			name:    "negative count rejected",
			in:      RunConfig{Count: -1, Parallel: 1},
			wantErr: "count",
		},
		{
			name:    "count above 3 rejected",
			in:      RunConfig{Count: 4, Parallel: 2},
			wantErr: "count",
		},
		{
			name:    "negative parallel rejected",
			in:      RunConfig{Count: 3, Parallel: -1},
			wantErr: "parallel",
		},
		{
			name:    "parallel above 3 rejected",
			in:      RunConfig{Count: 3, Parallel: 4},
			wantErr: "parallel",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateRunConfig(tc.in)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tc.wantErr)
				}
				if !strings.Contains(strings.ToLower(err.Error()), strings.ToLower(tc.wantErr)) {
					t.Fatalf("expected error containing %q, got %q", tc.wantErr, err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ValidateRunConfig(%+v) = %+v, want %+v", tc.in, got, tc.want)
			}
		})
	}
}

func TestRunEnforcesParallelLimitAndEmitsOrderedEvents(t *testing.T) {
	scorer := &stubScorer{builtAt: "2026-12-15T00:00:00Z"}
	runner := NewRunner(scorer)
	runner.GenerateChallenges = fixedChallenges

	var active atomic.Int32
	var maxActive atomic.Int32

	adp := &mockAdapter{
		name: "codex",
		runFn: func(
			ctx context.Context,
			target adapter.Target,
			challenge lmfpd.Challenge,
			opts adapter.SampleOptions,
			onUpdate func(adapter.SampleProgress),
		) adapter.SampleProgress {
			cur := active.Add(1)
			for {
				prev := maxActive.Load()
				if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer active.Add(-1)

			if onUpdate != nil {
				onUpdate(adapter.SampleProgress{
					State:         "waiting",
					ExpectedCount: challenge.ExpectedCount,
					Transport:     "cli",
				})
			}

			time.Sleep(25 * time.Millisecond)

			ttfb := int64(42)
			if onUpdate != nil {
				onUpdate(adapter.SampleProgress{
					State:         "streaming",
					Text:          "1, 2",
					Count:         2,
					ExpectedCount: challenge.ExpectedCount,
					FirstByteMs:   &ttfb,
					ElapsedMs:     50,
					Transport:     "cli",
				})
			}
			// Mutate local ttfb after callback to verify deep copy.
			ttfb = 999

			warning := "fallback to cli"
			if challenge.ID == "ch-3" {
				warning = "slow stream"
			}

			finalTTFB := int64(42)
			return adapter.SampleProgress{
				State:              "complete",
				Text:               "1, 2, 3, 4",
				RawText:            "1, 2, 3, 4",
				Count:              challenge.ExpectedCount,
				ExpectedCount:      challenge.ExpectedCount,
				FirstByteMs:        &finalTTFB,
				ElapsedMs:          120,
				Transport:          "cli",
				TransportSessionID: "sess-" + challenge.ID,
				TransportWarning:   warning,
			}
		},
	}

	var inCallback atomic.Int32
	var overlapping atomic.Bool
	var events []Event

	targets := []adapter.Target{
		{Tool: "codex", Name: "default", Profile: "work"},
	}
	cfg := RunConfig{
		Count:    3,
		Parallel: 2,
		Options: adapter.SampleOptions{
			Model:     "gpt-5.4",
			Effort:    "medium",
			Transport: "auto",
		},
	}

	runReport, err := runner.Run(context.Background(), adp, targets, cfg, func(ev Event) {
		if inCallback.Add(1) > 1 {
			overlapping.Store(true)
		}
		time.Sleep(2 * time.Millisecond)
		events = append(events, ev)
		inCallback.Add(-1)
	})
	if err != nil {
		t.Fatalf("Run returned error: %v", err)
	}

	if overlapping.Load() {
		t.Fatalf("onEvent callbacks overlapped concurrently")
	}
	if got := maxActive.Load(); got > 2 {
		t.Fatalf("max concurrent samples = %d, want <= 2", got)
	}
	if got := maxActive.Load(); got < 2 {
		t.Fatalf("max concurrent samples = %d, expected parallel execution up to 2", got)
	}
	if adp.validateCalls.Load() != 1 {
		t.Fatalf("validateCalls = %d, want 1", adp.validateCalls.Load())
	}

	// Verify event order: target_start, then 3 queued sample_updates in order 0,1,2, ..., target_done, run_done.
	if len(events) < 6 {
		t.Fatalf("expected at least 6 events, got %d", len(events))
	}
	if events[0].Kind != EventTargetStart || events[0].TargetIndex != 0 {
		t.Fatalf("events[0] = %+v, want target_start for target 0", events[0])
	}
	for i := 0; i < 3; i++ {
		ev := events[1+i]
		if ev.Kind != EventSampleUpdate || ev.SampleIndex != i || ev.Sample.State != "queued" {
			t.Fatalf("events[%d] = %+v, want queued sample_update for SampleIndex=%d", 1+i, ev, i)
		}
		if ev.Sample.Index != i+1 || ev.Sample.ChallengeID != fmt.Sprintf("ch-%d", i+1) {
			t.Fatalf("events[%d].Sample = %+v, unexpected Index/ChallengeID", 1+i, ev.Sample)
		}
	}
	if events[len(events)-2].Kind != EventTargetDone || events[len(events)-2].TargetReport == nil {
		t.Fatalf("penultimate event = %+v, want target_done with TargetReport", events[len(events)-2])
	}
	if events[len(events)-1].Kind != EventRunDone || events[len(events)-1].RunReport != runReport {
		t.Fatalf("last event = %+v, want run_done with RunReport", events[len(events)-1])
	}

	// Check deep copy of FirstByteMs on streaming events.
	for _, ev := range events {
		if ev.Kind == EventSampleUpdate && ev.Sample.State == "streaming" {
			if ev.Sample.FirstByteMs == nil || *ev.Sample.FirstByteMs != 42 {
				t.Fatalf("streaming event FirstByteMs = %v, want 42 (deep-copied)", ev.Sample.FirstByteMs)
			}
		}
	}

	// Check RunReport fields.
	if runReport.SchemaVersion != report.SchemaVersion {
		t.Fatalf("SchemaVersion = %q, want %q", runReport.SchemaVersion, report.SchemaVersion)
	}
	if runReport.BuiltAt != "2026-12-15T00:00:00Z" {
		t.Fatalf("BuiltAt = %q, want 2026-12-15T00:00:00Z", runReport.BuiltAt)
	}
	if _, err := time.Parse(time.RFC3339, runReport.CreatedAt); err != nil {
		t.Fatalf("CreatedAt %q is not valid RFC3339: %v", runReport.CreatedAt, err)
	}
	if len(runReport.Targets) != 1 {
		t.Fatalf("len(Targets) = %d, want 1", len(runReport.Targets))
	}

	tr := runReport.Targets[0]
	if tr.Analysis == nil || tr.Analysis.Prediction != "gpt-5.4" || tr.Analysis.UsedOutputs != 3 {
		t.Fatalf("unexpected Analysis: %+v", tr.Analysis)
	}
	if tr.Error != "" {
		t.Fatalf("unexpected target Error: %q", tr.Error)
	}
	if tr.Transport != "cli" || tr.Model != "gpt-5.4" || tr.Effort != "medium" {
		t.Fatalf("unexpected target metadata: transport=%q model=%q effort=%q", tr.Transport, tr.Model, tr.Effort)
	}
	wantWarnings := []string{"fallback to cli", "slow stream"}
	if !reflect.DeepEqual(tr.Warnings, wantWarnings) {
		t.Fatalf("Warnings = %v, want %v", tr.Warnings, wantWarnings)
	}
}

func TestRunSequentialTargetsAndPartialFailures(t *testing.T) {
	scorer := &stubScorer{builtAt: "2026-12-15T00:00:00Z"}
	runner := NewRunner(scorer)
	runner.GenerateChallenges = fixedChallenges

	var target1Finished atomic.Bool
	var target2StartedBeforeTarget1Done atomic.Bool

	adp := &mockAdapter{
		name: "codex",
		runFn: func(
			ctx context.Context,
			target adapter.Target,
			challenge lmfpd.Challenge,
			opts adapter.SampleOptions,
			onUpdate func(adapter.SampleProgress),
		) adapter.SampleProgress {
			if target.Name == "alpha" {
				state := "complete"
				if challenge.ID == "ch-3" {
					state = "truncated"
				}
				return adapter.SampleProgress{
					State:         state,
					Text:          "10, 20, 30",
					Count:         challenge.ExpectedCount,
					ExpectedCount: challenge.ExpectedCount,
					Transport:     "cli",
				}
			}

			if !target1Finished.Load() {
				target2StartedBeforeTarget1Done.Store(true)
			}
			return adapter.SampleProgress{
				State:         "failed",
				ExpectedCount: challenge.ExpectedCount,
				Transport:     "cli",
				Error:         fmt.Sprintf("HTTP 502 Bad Gateway (request_id=req_%s_xyz)", challenge.ID),
			}
		},
	}

	targets := []adapter.Target{
		{Tool: "codex", Name: "alpha", Profile: "alpha"},
		{Tool: "codex", Name: "beta", Profile: "beta"},
	}

	var targetEventOrder []string
	runReport, err := runner.Run(context.Background(), adp, targets, RunConfig{Count: 3, Parallel: 2}, func(ev Event) {
		switch ev.Kind {
		case EventTargetStart:
			targetEventOrder = append(targetEventOrder, fmt.Sprintf("start:%d", ev.TargetIndex))
		case EventTargetDone:
			if ev.TargetIndex == 0 {
				target1Finished.Store(true)
			}
			targetEventOrder = append(targetEventOrder, fmt.Sprintf("done:%d", ev.TargetIndex))
		}
	})
	if err != nil {
		t.Fatalf("Run returned error: %v", err)
	}

	if target2StartedBeforeTarget1Done.Load() {
		t.Fatalf("target 2 started before target 1 completed")
	}
	wantOrder := []string{"start:0", "done:0", "start:1", "done:1"}
	if !reflect.DeepEqual(targetEventOrder, wantOrder) {
		t.Fatalf("targetEventOrder = %v, want %v", targetEventOrder, wantOrder)
	}

	if len(runReport.Targets) != 2 {
		t.Fatalf("len(Targets) = %d, want 2", len(runReport.Targets))
	}

	t1 := runReport.Targets[0]
	if t1.Analysis == nil || t1.Analysis.UsedOutputs != 3 || t1.Error != "" {
		t.Fatalf("target 1 should be scored cleanly, got analysis=%+v error=%q", t1.Analysis, t1.Error)
	}
	if len(t1.ErrorGroups) != 0 {
		t.Fatalf("target 1 expected no error groups, got %+v", t1.ErrorGroups)
	}

	t2 := runReport.Targets[1]
	if t2.Analysis != nil {
		t.Fatalf("target 2 expected nil analysis, got %+v", t2.Analysis)
	}
	if len(t2.ErrorGroups) != 1 {
		t.Fatalf("target 2 expected 1 merged ErrorGroup, got %d (%+v)", len(t2.ErrorGroups), t2.ErrorGroups)
	}
	if !reflect.DeepEqual(t2.ErrorGroups[0].SampleIndices, []int{1, 2, 3}) {
		t.Fatalf("target 2 ErrorGroups[0].SampleIndices = %v, want [1 2 3]", t2.ErrorGroups[0].SampleIndices)
	}
	if t2.Error != t2.ErrorGroups[0].Summary || t2.Error == "" {
		t.Fatalf("target 2 Error = %q, want %q", t2.Error, t2.ErrorGroups[0].Summary)
	}
	if scorer.callCount() != 1 {
		t.Fatalf("scorer called %d times, want 1", scorer.callCount())
	}
}

func TestRunCancelsOnContextCancel(t *testing.T) {
	scorer := &stubScorer{builtAt: "2026-12-15T00:00:00Z"}
	runner := NewRunner(scorer)
	runner.GenerateChallenges = fixedChallenges

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var target2Calls atomic.Int32
	adp := &mockAdapter{
		name: "codex",
		runFn: func(
			ctx context.Context,
			target adapter.Target,
			challenge lmfpd.Challenge,
			opts adapter.SampleOptions,
			onUpdate func(adapter.SampleProgress),
		) adapter.SampleProgress {
			if target.Name == "second" {
				target2Calls.Add(1)
			}
			if onUpdate != nil {
				onUpdate(adapter.SampleProgress{
					State:         "waiting",
					ExpectedCount: challenge.ExpectedCount,
					Transport:     "cli",
				})
			}
			cancel()
			<-ctx.Done()
			return adapter.SampleProgress{
				State:         "cancelled",
				ExpectedCount: challenge.ExpectedCount,
				Error:         "Cancelled.",
				Transport:     "cli",
			}
		},
	}

	targets := []adapter.Target{
		{Tool: "codex", Name: "first"},
		{Tool: "codex", Name: "second"},
	}

	var events []Event
	doneCh := make(chan struct{})
	var runReport *report.RunReport
	var runErr error

	go func() {
		defer close(doneCh)
		runReport, runErr = runner.Run(ctx, adp, targets, RunConfig{Count: 3, Parallel: 1}, func(ev Event) {
			events = append(events, ev)
		})
	}()

	select {
	case <-doneCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("Run did not return promptly after context cancel")
	}

	if runErr != nil {
		t.Fatalf("Run returned error: %v", runErr)
	}
	if target2Calls.Load() != 0 {
		t.Fatalf("second target should not have been started, got %d calls", target2Calls.Load())
	}
	if len(runReport.Targets) != 1 {
		t.Fatalf("len(Targets) = %d, want 1 (second target skipped)", len(runReport.Targets))
	}

	t1 := runReport.Targets[0]
	if len(t1.Samples) != 3 {
		t.Fatalf("len(t1.Samples) = %d, want 3", len(t1.Samples))
	}
	for i, s := range t1.Samples {
		if s.State != "cancelled" {
			t.Fatalf("sample %d State = %q, want cancelled", i, s.State)
		}
		if s.Error != "Cancelled." {
			t.Fatalf("sample %d Error = %q, want Cancelled.", i, s.Error)
		}
	}
	if t1.Analysis != nil {
		t.Fatalf("expected nil Analysis on cancelled target, got %+v", t1.Analysis)
	}

	// Verify cancelled updates were emitted for indices 1 and 2 as well, plus target_done and run_done.
	cancelledUpdates := make(map[int]bool)
	var sawTargetDone, sawRunDone bool
	for _, ev := range events {
		if ev.Kind == EventSampleUpdate && ev.Sample.State == "cancelled" {
			cancelledUpdates[ev.SampleIndex] = true
		}
		if ev.Kind == EventTargetDone && ev.TargetIndex == 0 {
			sawTargetDone = true
		}
		if ev.Kind == EventRunDone {
			sawRunDone = true
		}
	}
	for i := 0; i < 3; i++ {
		if !cancelledUpdates[i] {
			t.Fatalf("expected cancelled EventSampleUpdate for SampleIndex=%d", i)
		}
	}
	if !sawTargetDone || !sawRunDone {
		t.Fatalf("expected target_done (%v) and run_done (%v) after cancel", sawTargetDone, sawRunDone)
	}
}

func TestRunFailsFastOnValidateError(t *testing.T) {
	scorer := &stubScorer{builtAt: "2026-12-15T00:00:00Z"}
	runner := NewRunner(scorer)

	var genCalls atomic.Int32
	runner.GenerateChallenges = func(count int) ([]lmfpd.Challenge, error) {
		genCalls.Add(1)
		return fixedChallenges(count)
	}

	validateErr := errors.New("codex executable not found")
	adp := &mockAdapter{
		name: "codex",
		validateFn: func(ctx context.Context, targets []adapter.Target, opts adapter.SampleOptions) error {
			return validateErr
		},
	}

	var eventCount atomic.Int32
	targets := []adapter.Target{{Tool: "codex", Name: "default"}}

	runReport, err := runner.Run(context.Background(), adp, targets, RunConfig{}, func(ev Event) {
		eventCount.Add(1)
	})
	if !errors.Is(err, validateErr) {
		t.Fatalf("Run error = %v, want %v", err, validateErr)
	}
	if runReport != nil {
		t.Fatalf("expected nil RunReport on validate failure, got %+v", runReport)
	}
	if adp.runCalls.Load() != 0 {
		t.Fatalf("expected 0 RunSample calls, got %d", adp.runCalls.Load())
	}
	if genCalls.Load() != 0 {
		t.Fatalf("expected 0 GenerateChallenges calls, got %d", genCalls.Load())
	}
	if scorer.callCount() != 0 {
		t.Fatalf("expected 0 Scorer.Analyze calls, got %d", scorer.callCount())
	}
	if eventCount.Load() != 0 {
		t.Fatalf("expected 0 events emitted, got %d", eventCount.Load())
	}
}
