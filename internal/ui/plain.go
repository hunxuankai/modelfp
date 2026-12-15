package ui

import (
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"github.com/hunxuankai/modelfp/internal/engine"
	"github.com/hunxuankai/modelfp/internal/report"
)

// IsInteractive reports whether f is connected to an interactive terminal (TTY).
func IsInteractive(f *os.File) bool {
	return f != nil && term.IsTerminal(int(f.Fd()))
}

// RenderPlainReport writes a zero-ANSI, human-readable detection report suitable
// for pipes, CI logs, and non-TTY terminals.
func RenderPlainReport(w io.Writer, r *report.RunReport, verbose bool) {
	if w == nil || r == nil {
		return
	}

	for i, target := range r.Targets {
		if i > 0 {
			fmt.Fprintln(w)
		}
		header := formatTargetHeader(target.Tool, target.Name, target.Model, target.Effort)
		fmt.Fprintln(w, header)

		for idx, s := range target.Samples {
			fmt.Fprintln(w, formatPlainSampleRow(idx, s))
		}

		if target.Analysis != nil {
			a := target.Analysis
			pred := analysisPredictionLabel(a)
			switch {
			case a.Decision == "not_model" || a.Decision == "unscorable":
				fmt.Fprintf(w, "  结果: %s\n", pred)
				if reason := strings.TrimSpace(a.Evidence.Reason); reason != "" {
					fmt.Fprintf(w, "  说明: %s\n", reason)
				}
				if a.Decision == "not_model" {
					fmt.Fprintf(w, "  提示: %s\n", notModelHint)
				}
			case a.Probability != nil:
				fmt.Fprintf(w, "  预测: %s (%.1f%%)\n", pred, *a.Probability*100)
			default:
				if a.RankingScore != nil {
					fmt.Fprintf(w, "  预测: %s (部分评分 · %.3f)\n", pred, *a.RankingScore)
				} else {
					fmt.Fprintf(w, "  预测: %s (部分评分)\n", pred)
				}
			}

			if runners := formatRunnerUps(a.Results, 3); runners != "" {
				fmt.Fprintf(w, "  次选: %s\n", runners)
			}
		}
		if target.Error != "" && (len(target.ErrorGroups) == 0 || target.Error != target.ErrorGroups[0].Summary) {
			fmt.Fprintf(w, "  错误: %s\n", target.Error)
		}

		for _, warn := range target.Warnings {
			if strings.TrimSpace(warn) == "" {
				continue
			}
			fmt.Fprintf(w, "  警告: %s\n", warn)
		}

		for _, g := range target.ErrorGroups {
			idxLabel := report.FormatSampleIndices(g.SampleIndices)
			if idxLabel != "" {
				fmt.Fprintf(w, "  错误: %s · %s\n", idxLabel, g.Summary)
			} else {
				fmt.Fprintf(w, "  错误: %s\n", g.Summary)
			}
			if verbose {
				for _, d := range g.Details {
					for lineIdx, line := range strings.Split(d.Message, "\n") {
						if lineIdx == 0 {
							fmt.Fprintf(w, "    #%d: %s\n", d.SampleIndex, line)
						} else {
							fmt.Fprintf(w, "        %s\n", line)
						}
					}
				}
			}
		}
	}

	if len(r.Targets) > 0 {
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, formatFooterMeta(r.BuiltAt))
}

// RenderPlainEvent prints lightweight progress lines for non-TTY streaming runs.
func RenderPlainEvent(w io.Writer, ev engine.Event) {
	if w == nil {
		return
	}
	switch ev.Kind {
	case engine.EventTargetStart:
		fmt.Fprintf(w, "检测目标: %s\n", formatTargetHeader(ev.Target.Tool, ev.Target.Name, "", ""))
	case engine.EventSampleUpdate:
		switch strings.ToLower(strings.TrimSpace(ev.Sample.State)) {
		case "complete", "truncated", "failed", "cancelled":
			fmt.Fprintln(w, formatPlainSampleRow(ev.SampleIndex, ev.Sample))
		}
	}
}

func formatPlainSampleRow(fallbackIdx int, s report.SampleReport) string {
	num := s.Index
	if num <= 0 {
		num = fallbackIdx + 1
	}

	var label string
	switch strings.ToLower(strings.TrimSpace(s.State)) {
	case "queued", "":
		label = "Queued   "
	case "waiting":
		label = "Waiting  "
	case "streaming":
		label = "Streaming"
	case "complete":
		label = "Complete "
	case "truncated":
		label = "Truncated"
	case "failed":
		label = "Failed   "
	case "cancelled":
		label = "Cancelled"
	default:
		label = fmt.Sprintf("%-9s", s.State)
	}

	countStr := formatSampleCount(s.Count, s.ExpectedCount)
	row := fmt.Sprintf("  #%-2d %s  %-9s", num, label, countStr)
	if s.ElapsedMs > 0 {
		row += fmt.Sprintf(" (%.1fs)", float64(s.ElapsedMs)/1000.0)
	}
	return strings.TrimRight(row, " ")
}
