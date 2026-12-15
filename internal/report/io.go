package report

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

const maxAnalyzeOutputs = 3

// Analyzer abstracts fingerprint scoring (satisfied by *lmfpd.Detector).
type Analyzer interface {
	BuiltAt() string
	Analyze(outputs []lmfpd.Output, strict bool) (*lmfpd.Analysis, error)
}

var _ Analyzer = (*lmfpd.Detector)(nil)

// Save writes r as indented JSON with a trailing newline, creating parent directories if needed.
func Save(path string, r *RunReport) error {
	if r == nil {
		return errors.New("report: cannot save nil report")
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("report: create directory %q: %w", dir, err)
		}
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fmt.Errorf("report: marshal json: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("report: write %q: %w", path, err)
	}
	return nil
}

// Load reads and validates a saved RunReport from disk.
func Load(path string) (*RunReport, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("report: read %q: %w", path, err)
	}
	var r RunReport
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("report: decode %q: %w", path, err)
	}
	if len(r.Targets) == 0 {
		return nil, fmt.Errorf("report: %q contains no targets", path)
	}
	return &r, nil
}

// Reanalyze clones r and re-scores each target's outputs using analyzer.
func Reanalyze(r *RunReport, analyzer Analyzer, strict bool) (*RunReport, error) {
	if r == nil {
		return nil, errors.New("report: cannot reanalyze nil report")
	}
	if analyzer == nil {
		return nil, errors.New("report: nil analyzer")
	}

	out := &RunReport{
		SchemaVersion: r.SchemaVersion,
		CreatedAt:     r.CreatedAt,
		BuiltAt:       analyzer.BuiltAt(),
		Targets:       make([]TargetReport, len(r.Targets)),
	}

	for i, src := range r.Targets {
		dst := cloneTarget(src)
		dst.ErrorGroups = GroupSampleErrors(dst.Samples)

		outputs := collectOutputs(dst.Samples)
		if len(outputs) > 0 {
			analysis, err := analyzer.Analyze(outputs, strict)
			if err != nil {
				return nil, fmt.Errorf("report: reanalyze target %q: %w", dst.Name, err)
			}
			dst.Analysis = analysis
		} else {
			dst.Analysis = nil
		}

		out.Targets[i] = dst
	}

	return out, nil
}

func cloneTarget(src TargetReport) TargetReport {
	dst := src
	if src.Samples != nil {
		dst.Samples = make([]SampleReport, len(src.Samples))
		for i, s := range src.Samples {
			if s.FirstByteMs != nil {
				v := *s.FirstByteMs
				s.FirstByteMs = &v
			}
			dst.Samples[i] = s
		}
	}
	if src.Warnings != nil {
		dst.Warnings = make([]string, len(src.Warnings))
		copy(dst.Warnings, src.Warnings)
	}
	dst.ErrorGroups = nil
	return dst
}

func collectOutputs(samples []SampleReport) []lmfpd.Output {
	outputs := make([]lmfpd.Output, 0, maxAnalyzeOutputs)
	for _, s := range samples {
		if len(outputs) >= maxAnalyzeOutputs {
			break
		}
		if s.State == "failed" || s.State == "cancelled" {
			continue
		}
		if strings.TrimSpace(s.Text) == "" || s.ExpectedCount <= 0 {
			continue
		}
		outputs = append(outputs, lmfpd.Output{
			Text:          s.Text,
			ExpectedCount: s.ExpectedCount,
		})
	}
	return outputs
}
