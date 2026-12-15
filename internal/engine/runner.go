package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/hunxuankai/modelfp/internal/adapter"
	"github.com/hunxuankai/modelfp/internal/report"
)

// Scorer abstracts the fingerprint detector used to score collected outputs.
type Scorer interface {
	BuiltAt() string
	Analyze(outputs []lmfpd.Output, strict bool) (*lmfpd.Analysis, error)
}

var _ Scorer = (*lmfpd.Detector)(nil)

const (
	EventTargetStart  = "target_start"
	EventSampleUpdate = "sample_update"
	EventTargetDone   = "target_done"
	EventRunDone      = "run_done"
)

// Event represents a serialized lifecycle or progress notification emitted by Runner.Run.
type Event struct {
	Kind         string
	TargetIndex  int
	SampleIndex  int // 0-based index into target's samples
	Target       adapter.Target
	Sample       report.SampleReport
	TargetReport *report.TargetReport
	RunReport    *report.RunReport
}

// RunConfig configures sample count, per-target concurrency, and adapter options.
type RunConfig struct {
	Count    int // 1..3, default 3
	Parallel int // 1..3, default 3 (capped at Count)
	Options  adapter.SampleOptions
}

// ValidateRunConfig applies defaults and validates RunConfig bounds and flag combinations.
func ValidateRunConfig(cfg RunConfig) (RunConfig, error) {
	if cfg.Count == 0 {
		cfg.Count = 3
	}
	if cfg.Count < 1 || cfg.Count > 3 {
		return RunConfig{}, fmt.Errorf("invalid count %d: must be between 1 and 3", cfg.Count)
	}

	if cfg.Parallel == 0 {
		cfg.Parallel = 3
	}
	if cfg.Parallel < 1 || cfg.Parallel > 3 {
		return RunConfig{}, fmt.Errorf("invalid parallel %d: must be between 1 and 3", cfg.Parallel)
	}
	if cfg.Parallel > cfg.Count {
		cfg.Parallel = cfg.Count
	}

	if cfg.Options.Strict && cfg.Count != 3 {
		return RunConfig{}, errors.New("--strict requires --count 3.")
	}

	return cfg, nil
}

// Runner orchestrates challenge generation, concurrent sampling, and scoring across targets.
type Runner struct {
	Scorer             Scorer
	GenerateChallenges func(count int) ([]lmfpd.Challenge, error)
}

// NewRunner creates a Runner backed by scorer and the default lmfpd challenge generator.
func NewRunner(scorer Scorer) *Runner {
	return &Runner{
		Scorer:             scorer,
		GenerateChallenges: lmfpd.GenerateChallenges,
	}
}

// Run validates the adapter and targets up front, executes targets sequentially with bounded
// per-target sample concurrency, scores collected replies, and emits serialized events.
func (r *Runner) Run(
	ctx context.Context,
	adp adapter.Adapter,
	targets []adapter.Target,
	cfg RunConfig,
	onEvent func(Event),
) (*report.RunReport, error) {
	if r == nil {
		return nil, errors.New("runner is nil")
	}
	if r.Scorer == nil {
		return nil, errors.New("runner scorer is nil")
	}
	if adp == nil {
		return nil, errors.New("adapter is nil")
	}
	if len(targets) == 0 {
		return nil, errors.New("at least one target is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	validatedCfg, err := ValidateRunConfig(cfg)
	if err != nil {
		return nil, err
	}

	if err := adp.Validate(ctx, targets, validatedCfg.Options); err != nil {
		return nil, err
	}

	genChallenges := r.GenerateChallenges
	if genChallenges == nil {
		genChallenges = lmfpd.GenerateChallenges
	}

	runReport := &report.RunReport{
		SchemaVersion: report.SchemaVersion,
		CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		BuiltAt:       r.Scorer.BuiltAt(),
		Targets:       make([]report.TargetReport, 0, len(targets)),
	}

	var emitMu sync.Mutex
	emit := func(ev Event) {
		if onEvent == nil {
			return
		}
		emitMu.Lock()
		defer emitMu.Unlock()
		onEvent(ev)
	}

	for targetIdx, target := range targets {
		emit(Event{
			Kind:        EventTargetStart,
			TargetIndex: targetIdx,
			Target:      target,
		})

		challenges, err := genChallenges(validatedCfg.Count)
		if err != nil {
			return nil, fmt.Errorf("generate challenges: %w", err)
		}

		samples := make([]report.SampleReport, len(challenges))
		for i, ch := range challenges {
			samples[i] = report.SampleReport{
				Index:         i + 1,
				ChallengeID:   ch.ID,
				State:         "queued",
				ExpectedCount: ch.ExpectedCount,
			}
		}

		for i := range samples {
			emit(Event{
				Kind:        EventSampleUpdate,
				TargetIndex: targetIdx,
				SampleIndex: i,
				Target:      target,
				Sample:      cloneSampleReport(samples[i]),
			})
		}

		var samplesMu sync.Mutex
		var nextIdx atomic.Int64
		var wg sync.WaitGroup

		workerCount := validatedCfg.Parallel
		if workerCount > len(challenges) {
			workerCount = len(challenges)
		}

		for w := 0; w < workerCount; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					idx := int(nextIdx.Add(1) - 1)
					if idx >= len(challenges) {
						return
					}
					ch := challenges[idx]

					if ctx.Err() != nil {
						samplesMu.Lock()
						samples[idx].State = "cancelled"
						samples[idx].Error = "Cancelled."
						snapshot := cloneSampleReport(samples[idx])
						samplesMu.Unlock()

						emit(Event{
							Kind:        EventSampleUpdate,
							TargetIndex: targetIdx,
							SampleIndex: idx,
							Target:      target,
							Sample:      snapshot,
						})
						continue
					}

					onProgress := func(p adapter.SampleProgress) {
						sr := progressToSampleReport(idx+1, ch, p)
						samplesMu.Lock()
						samples[idx] = sr
						snapshot := cloneSampleReport(sr)
						samplesMu.Unlock()

						emit(Event{
							Kind:        EventSampleUpdate,
							TargetIndex: targetIdx,
							SampleIndex: idx,
							Target:      target,
							Sample:      snapshot,
						})
					}

					settled := adp.RunSample(ctx, target, ch, validatedCfg.Options, onProgress)
					finalSR := progressToSampleReport(idx+1, ch, settled)
					if finalSR.State == "" && ctx.Err() != nil {
						finalSR.State = "cancelled"
						if finalSR.Error == "" {
							finalSR.Error = "Cancelled."
						}
					}

					samplesMu.Lock()
					prev := samples[idx]
					samples[idx] = finalSR
					changed := !sampleReportsEqual(prev, finalSR)
					snapshot := cloneSampleReport(finalSR)
					samplesMu.Unlock()

					if changed {
						emit(Event{
							Kind:        EventSampleUpdate,
							TargetIndex: targetIdx,
							SampleIndex: idx,
							Target:      target,
							Sample:      snapshot,
						})
					}
				}
			}()
		}

		wg.Wait()

		if ctx.Err() != nil {
			for i := range samples {
				if samples[i].State == "queued" {
					samples[i].State = "cancelled"
					samples[i].Error = "Cancelled."
					emit(Event{
						Kind:        EventSampleUpdate,
						TargetIndex: targetIdx,
						SampleIndex: i,
						Target:      target,
						Sample:      cloneSampleReport(samples[i]),
					})
				}
			}
		}

		tool := target.Tool
		if tool == "" {
			tool = adp.Name()
		}

		transport := firstNonEmptyTransport(samples, validatedCfg.Options.Transport)
		warnings := collectUniqueWarnings(samples)
		errorGroups := report.GroupSampleErrors(samples)

		outputs := make([]lmfpd.Output, 0, len(samples))
		for _, s := range samples {
			if (s.State == "complete" || s.State == "truncated") && s.Text != "" && s.ExpectedCount > 0 {
				outputs = append(outputs, lmfpd.Output{
					Text:          s.Text,
					ExpectedCount: s.ExpectedCount,
				})
			}
		}

		targetReport := report.TargetReport{
			Tool:        tool,
			Name:        target.Name,
			Profile:     target.Profile,
			Transport:   transport,
			Model:       validatedCfg.Options.Model,
			Effort:      validatedCfg.Options.Effort,
			Samples:     samples,
			ErrorGroups: errorGroups,
			Warnings:    warnings,
		}

		if len(outputs) > 0 {
			analysis, analyzeErr := r.Scorer.Analyze(outputs, validatedCfg.Options.Strict)
			if analyzeErr != nil {
				targetReport.Error = analyzeErr.Error()
			} else {
				targetReport.Analysis = analysis
			}
		} else {
			switch {
			case len(targetReport.ErrorGroups) > 0:
				targetReport.Error = targetReport.ErrorGroups[0].Summary
			case ctx.Err() != nil:
				targetReport.Error = "Cancelled."
			default:
				targetReport.Error = "No valid samples collected."
			}
		}

		runReport.Targets = append(runReport.Targets, targetReport)

		targetCopy := cloneTargetReport(targetReport)
		emit(Event{
			Kind:         EventTargetDone,
			TargetIndex:  targetIdx,
			Target:       target,
			TargetReport: &targetCopy,
		})

		if ctx.Err() != nil {
			break
		}
	}

	emit(Event{
		Kind:      EventRunDone,
		RunReport: runReport,
	})

	return runReport, nil
}

func progressToSampleReport(index int, challenge lmfpd.Challenge, p adapter.SampleProgress) report.SampleReport {
	expected := p.ExpectedCount
	if expected <= 0 {
		expected = challenge.ExpectedCount
	}
	return report.SampleReport{
		Index:              index,
		ChallengeID:        challenge.ID,
		State:              p.State,
		Text:               p.Text,
		RawText:            p.RawText,
		Count:              p.Count,
		ExpectedCount:      expected,
		FirstByteMs:        cloneInt64Ptr(p.FirstByteMs),
		ElapsedMs:          p.ElapsedMs,
		Error:              p.Error,
		Transport:          p.Transport,
		TransportSessionID: p.TransportSessionID,
		TransportWarning:   p.TransportWarning,
	}
}

func cloneInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneSampleReport(s report.SampleReport) report.SampleReport {
	s.FirstByteMs = cloneInt64Ptr(s.FirstByteMs)
	return s
}

func cloneTargetReport(t report.TargetReport) report.TargetReport {
	if t.Samples != nil {
		samples := make([]report.SampleReport, len(t.Samples))
		for i, s := range t.Samples {
			samples[i] = cloneSampleReport(s)
		}
		t.Samples = samples
	}
	if t.Warnings != nil {
		warnings := make([]string, len(t.Warnings))
		copy(warnings, t.Warnings)
		t.Warnings = warnings
	}
	if t.ErrorGroups != nil {
		groups := make([]report.ErrorGroup, len(t.ErrorGroups))
		for i, g := range t.ErrorGroups {
			if g.SampleIndices != nil {
				idx := make([]int, len(g.SampleIndices))
				copy(idx, g.SampleIndices)
				g.SampleIndices = idx
			}
			if g.Details != nil {
				details := make([]report.SampleErrorDetail, len(g.Details))
				copy(details, g.Details)
				g.Details = details
			}
			groups[i] = g
		}
		t.ErrorGroups = groups
	}
	return t
}

func sampleReportsEqual(a, b report.SampleReport) bool {
	if a.Index != b.Index ||
		a.ChallengeID != b.ChallengeID ||
		a.State != b.State ||
		a.Text != b.Text ||
		a.RawText != b.RawText ||
		a.Count != b.Count ||
		a.ExpectedCount != b.ExpectedCount ||
		a.ElapsedMs != b.ElapsedMs ||
		a.Error != b.Error ||
		a.Transport != b.Transport ||
		a.TransportSessionID != b.TransportSessionID ||
		a.TransportWarning != b.TransportWarning {
		return false
	}
	if (a.FirstByteMs == nil) != (b.FirstByteMs == nil) {
		return false
	}
	if a.FirstByteMs != nil && *a.FirstByteMs != *b.FirstByteMs {
		return false
	}
	return true
}

func firstNonEmptyTransport(samples []report.SampleReport, fallback string) string {
	for _, s := range samples {
		if t := strings.TrimSpace(s.Transport); t != "" {
			return t
		}
	}
	return strings.TrimSpace(fallback)
}

func collectUniqueWarnings(samples []report.SampleReport) []string {
	var warnings []string
	seen := make(map[string]struct{})
	for _, s := range samples {
		w := strings.TrimSpace(s.TransportWarning)
		if w == "" {
			continue
		}
		if _, ok := seen[w]; ok {
			continue
		}
		seen[w] = struct{}{}
		warnings = append(warnings, w)
	}
	return warnings
}
