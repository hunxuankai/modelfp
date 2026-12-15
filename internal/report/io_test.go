package report

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

type stubAnalyzer struct {
	builtAt   string
	calls     [][]lmfpd.Output
	stricts   []bool
	err       error
	resultFor func(outputs []lmfpd.Output) *lmfpd.Analysis
}

func (s *stubAnalyzer) BuiltAt() string {
	return s.builtAt
}

func (s *stubAnalyzer) Analyze(outputs []lmfpd.Output, strict bool) (*lmfpd.Analysis, error) {
	cp := make([]lmfpd.Output, len(outputs))
	copy(cp, outputs)
	s.calls = append(s.calls, cp)
	s.stricts = append(s.stricts, strict)
	if s.err != nil {
		return nil, s.err
	}
	if s.resultFor != nil {
		return s.resultFor(outputs), nil
	}
	return &lmfpd.Analysis{
		Decision:       "scored",
		Prediction:     "gpt-5.4",
		PredictionName: "GPT-5.4",
		UsedOutputs:    len(outputs),
	}, nil
}

func TestSaveAndLoadRunReport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "report.json")
	fb := int64(420)
	in := &RunReport{
		SchemaVersion: SchemaVersion,
		CreatedAt:     "2026-12-15T12:00:00Z",
		BuiltAt:       "2026-12-12T00:00:00Z",
		Targets: []TargetReport{{
			Tool:      "codex",
			Name:      "my-provider",
			Profile:   "my-provider",
			Transport: "exec",
			Model:     "gpt-5.4",
			Effort:    "medium",
			Samples: []SampleReport{{
				Index:         1,
				ChallengeID:   "c1",
				State:         "complete",
				Text:          "1, 2, 3",
				ExpectedCount: 300,
				Count:         3,
				FirstByteMs:   &fb,
				ElapsedMs:     1200,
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
	if out.SchemaVersion != SchemaVersion || out.BuiltAt != in.BuiltAt || len(out.Targets) != 1 || out.Targets[0].Name != "my-provider" {
		t.Fatalf("round-trip mismatch: %+v", out)
	}
	if out.Targets[0].Samples[0].FirstByteMs == nil || *out.Targets[0].Samples[0].FirstByteMs != 420 {
		t.Fatalf("first_byte_ms mismatch: %+v", out.Targets[0].Samples[0].FirstByteMs)
	}

	// Empty targets should fail Load validation.
	emptyPath := filepath.Join(dir, "empty.json")
	if err := Save(emptyPath, &RunReport{SchemaVersion: SchemaVersion}); err != nil {
		t.Fatalf("Save empty failed: %v", err)
	}
	if _, err := Load(emptyPath); err == nil {
		t.Fatal("expected Load to fail for report with no targets")
	}
}

func TestReanalyzeReport(t *testing.T) {
	fb := int64(100)
	orig := &RunReport{
		SchemaVersion: SchemaVersion,
		CreatedAt:     "2026-12-15T08:00:00Z",
		BuiltAt:       "2026-12-01T00:00:00Z",
		Targets: []TargetReport{
			{
				Tool: "codex",
				Name: "alpha",
				Samples: []SampleReport{
					{Index: 1, State: "complete", Text: "10, 20, 30", ExpectedCount: 300, FirstByteMs: &fb},
					{Index: 2, State: "truncated", Text: "40, 50", ExpectedCount: 300},
					{Index: 3, State: "complete", Text: "60, 70, 80", ExpectedCount: 300},
					{Index: 4, State: "complete", Text: "90, 100", ExpectedCount: 300},
				},
			},
			{
				Tool: "claude",
				Name: "beta",
				Samples: []SampleReport{
					{Index: 1, State: "failed", Error: "HTTP 403 Forbidden (request_id: req_1111)"},
					{Index: 2, State: "failed", Error: "HTTP 403 Forbidden (request_id: req_2222)"},
				},
			},
		},
	}

	stub := &stubAnalyzer{builtAt: "2026-12-15T00:00:00Z"}
	reanalyzed, err := Reanalyze(orig, stub, true)
	if err != nil {
		t.Fatalf("Reanalyze failed: %v", err)
	}

	if reanalyzed.BuiltAt != "2026-12-15T00:00:00Z" {
		t.Fatalf("expected refreshed BuiltAt, got %q", reanalyzed.BuiltAt)
	}
	if orig.BuiltAt != "2026-12-01T00:00:00Z" || orig.Targets[0].Analysis != nil {
		t.Fatalf("Reanalyze mutated input report: %+v", orig)
	}

	if len(stub.calls) != 1 {
		t.Fatalf("expected 1 Analyze call (only target with outputs), got %d", len(stub.calls))
	}
	if len(stub.calls[0]) != 3 {
		t.Fatalf("expected at most 3 outputs passed to Analyze, got %d", len(stub.calls[0]))
	}
	if !stub.stricts[0] {
		t.Fatalf("expected strict=true passed to Analyze")
	}

	if reanalyzed.Targets[0].Analysis == nil || reanalyzed.Targets[0].Analysis.Prediction != "gpt-5.4" {
		t.Fatalf("expected updated analysis on target 0, got %+v", reanalyzed.Targets[0].Analysis)
	}
	if reanalyzed.Targets[1].Analysis != nil {
		t.Fatalf("expected nil analysis for target with no outputs, got %+v", reanalyzed.Targets[1].Analysis)
	}
	if len(reanalyzed.Targets[1].ErrorGroups) != 1 || len(reanalyzed.Targets[1].ErrorGroups[0].SampleIndices) != 2 {
		t.Fatalf("expected refreshed ErrorGroups on target 1, got %+v", reanalyzed.Targets[1].ErrorGroups)
	}

	// Verify analyzer error propagation.
	failingStub := &stubAnalyzer{builtAt: "2026-12-15T00:00:00Z", err: errors.New("boom")}
	if _, err := Reanalyze(orig, failingStub, false); err == nil {
		t.Fatal("expected Reanalyze to return analyzer error")
	}
}

func TestSaveLoadReanalyzeErrorCases(t *testing.T) {
	dir := t.TempDir()

	if err := Save(filepath.Join(dir, "nil.json"), nil); err == nil {
		t.Fatal("expected Save(path, nil) to fail")
	}

	if _, err := Load(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("expected Load on missing file to fail")
	}

	malformedPath := filepath.Join(dir, "malformed.json")
	if err := os.WriteFile(malformedPath, []byte("{not valid json"), 0o644); err != nil {
		t.Fatalf("write malformed json: %v", err)
	}
	if _, err := Load(malformedPath); err == nil {
		t.Fatal("expected Load on malformed JSON to fail")
	}

	stub := &stubAnalyzer{builtAt: "2026-12-15T00:00:00Z"}
	if _, err := Reanalyze(nil, stub, false); err == nil {
		t.Fatal("expected Reanalyze(nil, ...) to fail")
	}

	r := &RunReport{
		SchemaVersion: SchemaVersion,
		Targets:       []TargetReport{{Tool: "codex", Name: "alpha"}},
	}
	if _, err := Reanalyze(r, nil, false); err == nil {
		t.Fatal("expected Reanalyze(r, nil, ...) to fail")
	}
}
