package ui

import (
	"bytes"
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/hunxuankai/modelfp/internal/adapter"
	"github.com/hunxuankai/modelfp/internal/engine"
	"github.com/hunxuankai/modelfp/internal/report"
)

func floatPtr(v float64) *float64 { return &v }

func isQuitCmd(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	msg := cmd()
	_, ok := msg.(tea.QuitMsg)
	return ok
}

func TestModelErrorDetailToggleWithoutRerun(t *testing.T) {
	m := NewModel(nil, nil, "codex", "2026-12-14T00:00:00Z")
	target := adapter.Target{Tool: "codex", Name: "my-provider", Profile: "my-provider"}

	var model tea.Model = m
	var cmd tea.Cmd

	model, _ = model.Update(EventMsg{Event: engine.Event{
		Kind:        engine.EventTargetStart,
		TargetIndex: 0,
		Target:      target,
	}})

	rawDetails := []string{
		"HTTP 403 Forbidden: Provider does not allow codex exec (request_id=req_alpha_001)",
		"HTTP 403 Forbidden: Provider does not allow codex exec (request_id=req_beta_002)",
		"HTTP 403 Forbidden: Provider does not allow codex exec (request_id=req_gamma_003)",
	}
	samples := make([]report.SampleReport, 3)
	for i := 0; i < 3; i++ {
		samples[i] = report.SampleReport{
			Index:         i + 1,
			State:         "failed",
			Count:         0,
			ExpectedCount: 317,
			ElapsedMs:     400,
			Error:         rawDetails[i],
		}
		model, _ = model.Update(EventMsg{Event: engine.Event{
			Kind:        engine.EventSampleUpdate,
			TargetIndex: 0,
			SampleIndex: i,
			Target:      target,
			Sample:      samples[i],
		}})
	}

	targetReport := report.TargetReport{
		Tool:    "codex",
		Name:    "my-provider",
		Profile: "my-provider",
		Samples: samples,
		Error:   "HTTP 403 Forbidden: Provider does not allow codex exec",
		ErrorGroups: []report.ErrorGroup{
			{
				SampleIndices: []int{1, 2, 3},
				Summary:       "HTTP 403 Forbidden: Provider does not allow codex exec",
				Details: []report.SampleErrorDetail{
					{SampleIndex: 1, Message: rawDetails[0]},
					{SampleIndex: 2, Message: rawDetails[1]},
					{SampleIndex: 3, Message: rawDetails[2]},
				},
			},
		},
	}

	model, _ = model.Update(EventMsg{Event: engine.Event{
		Kind:         engine.EventTargetDone,
		TargetIndex:  0,
		Target:       target,
		TargetReport: &targetReport,
	}})

	runReport := &report.RunReport{
		SchemaVersion: report.SchemaVersion,
		BuiltAt:       "2026-12-14T00:00:00Z",
		Targets:       []report.TargetReport{targetReport},
	}
	model, cmd = model.Update(EventMsg{Event: engine.Event{
		Kind:      engine.EventRunDone,
		RunReport: runReport,
	}})

	if isQuitCmd(cmd) {
		t.Fatalf("expected model to stay open when inspectable errors exist, got Quit cmd")
	}

	view := model.View()
	if view.AltScreen {
		t.Fatalf("expected dynamic inline rendering (AltScreen == false), got AltScreen == true")
	}
	collapsed := view.Content
	for _, want := range []string{
		"#1, #2, #3",
		"HTTP 403 Forbidden: Provider does not allow codex exec",
		"D 展开详情 · Enter / Q 退出",
		"2026-12-14T00:00:00Z",
		"统计推断",
	} {
		if !strings.Contains(collapsed, want) {
			t.Errorf("collapsed view missing %q\nview:\n%s", want, collapsed)
		}
	}
	for _, hidden := range []string{"req_alpha_001", "req_beta_002", "req_gamma_003"} {
		if strings.Contains(collapsed, hidden) {
			t.Errorf("collapsed view should not show raw detail token %q\nview:\n%s", hidden, collapsed)
		}
	}

	// Press 'd' to expand details without re-running.
	model, cmd = model.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if cmd != nil {
		t.Fatalf("expected nil cmd on 'd' toggle (no re-run), got non-nil cmd")
	}
	expandedView := model.View()
	if expandedView.AltScreen {
		t.Fatalf("expected AltScreen == false when expanded")
	}
	expanded := expandedView.Content
	for _, want := range []string{
		"#1:", "req_alpha_001",
		"#2:", "req_beta_002",
		"#3:", "req_gamma_003",
		"D 收起详情",
	} {
		if !strings.Contains(expanded, want) {
			t.Errorf("expanded view missing %q\nview:\n%s", want, expanded)
		}
	}

	// Press 'D' to collapse details back.
	model, cmd = model.Update(tea.KeyPressMsg{Code: 'D', Text: "D"})
	if cmd != nil {
		t.Fatalf("expected nil cmd on 'D' toggle, got non-nil cmd")
	}
	recollapsed := model.View().Content
	if !strings.Contains(recollapsed, "D 展开详情") {
		t.Errorf("expected recollapsed footer hint 'D 展开详情'\nview:\n%s", recollapsed)
	}
	for _, hidden := range []string{"req_alpha_001", "req_beta_002", "req_gamma_003"} {
		if strings.Contains(recollapsed, hidden) {
			t.Errorf("recollapsed view should hide raw detail token %q\nview:\n%s", hidden, recollapsed)
		}
	}
}

func TestModelAutoExitsWhenNoErrors(t *testing.T) {
	m := NewModel(nil, nil, "codex", "2026-12-14T00:00:00Z")
	target := adapter.Target{Tool: "codex", Name: "default"}

	targetReport := report.TargetReport{
		Tool: "codex",
		Name: "default",
		Samples: []report.SampleReport{
			{Index: 1, State: "complete", Count: 300, ExpectedCount: 300, ElapsedMs: 2400},
			{Index: 2, State: "complete", Count: 312, ExpectedCount: 312, ElapsedMs: 2600},
			{Index: 3, State: "complete", Count: 305, ExpectedCount: 305, ElapsedMs: 2100},
		},
		Analysis: &lmfpd.Analysis{
			Decision:       "scored",
			Prediction:     "gpt-5.4",
			PredictionName: "GPT-5.4",
			Probability:    floatPtr(0.942),
			Results: []lmfpd.AnalysisResult{
				{Model: "gpt-5.4", DisplayName: "GPT-5.4", Score: 0.91, Probability: floatPtr(0.942)},
				{Model: "claude-opus-4.6", DisplayName: "Claude Opus 4.6", Score: 0.62, Probability: floatPtr(0.041)},
			},
		},
	}

	var model tea.Model = m
	model, _ = model.Update(EventMsg{Event: engine.Event{
		Kind:         engine.EventTargetDone,
		TargetIndex:  0,
		Target:       target,
		TargetReport: &targetReport,
	}})

	runReport := &report.RunReport{
		SchemaVersion: report.SchemaVersion,
		BuiltAt:       "2026-12-14T00:00:00Z",
		Targets:       []report.TargetReport{targetReport},
	}
	model, cmd := model.Update(EventMsg{Event: engine.Event{
		Kind:      engine.EventRunDone,
		RunReport: runReport,
	}})

	if !isQuitCmd(cmd) {
		t.Fatalf("expected tea.Quit cmd when run finishes with zero errors")
	}

	content := model.View().Content
	for _, want := range []string{"GPT-5.4", "94.2%", "Claude Opus 4.6", "2026-12-14T00:00:00Z"} {
		if !strings.Contains(content, want) {
			t.Errorf("success view missing %q\nview:\n%s", want, content)
		}
	}
}

func TestModelQuitKeysOnErrorScreen(t *testing.T) {
	keys := []struct {
		name string
		msg  tea.KeyPressMsg
	}{
		{name: "enter", msg: tea.KeyPressMsg{Code: tea.KeyEnter}},
		{name: "q", msg: tea.KeyPressMsg{Code: 'q', Text: "q"}},
		{name: "Q", msg: tea.KeyPressMsg{Code: 'Q', Text: "Q"}},
		{name: "esc", msg: tea.KeyPressMsg{Code: tea.KeyEsc}},
		{name: "ctrl+c", msg: tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}},
	}

	for _, tc := range keys {
		t.Run(tc.name, func(t *testing.T) {
			m := NewModel(nil, nil, "claude", "2026-12-14T00:00:00Z")
			errReport := &report.RunReport{
				SchemaVersion: report.SchemaVersion,
				BuiltAt:       "2026-12-14T00:00:00Z",
				Targets: []report.TargetReport{
					{
						Tool: "claude",
						Name: "work.json",
						ErrorGroups: []report.ErrorGroup{
							{
								SampleIndices: []int{1},
								Summary:       "HTTP 401 Unauthorized",
								Details:       []report.SampleErrorDetail{{SampleIndex: 1, Message: "HTTP 401 Unauthorized (req_123)"}},
							},
						},
					},
				},
			}
			var model tea.Model = m
			model, cmd := model.Update(DoneMsg{Report: errReport})
			if isQuitCmd(cmd) {
				t.Fatalf("expected error screen to stay open before key press")
			}

			_, quitCmd := model.Update(tc.msg)
			if !isQuitCmd(quitCmd) {
				t.Fatalf("expected key %q to return tea.Quit on finished error screen", tc.name)
			}
		})
	}
}

func TestModelCtrlCCancelsWhileRunning(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cancelled := false
	wrappedCancel := func() {
		cancelled = true
		cancel()
	}

	m := NewModel(nil, wrappedCancel, "codex", "2026-12-14T00:00:00Z")
	var model tea.Model = m

	model, cmd := model.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if !cancelled || ctx.Err() == nil {
		t.Fatalf("expected Ctrl+C while running to invoke cancel func")
	}
	if isQuitCmd(cmd) {
		t.Fatalf("expected first Ctrl+C while running to let engine settle rather than immediately quitting")
	}

	// Second Ctrl+C force quits cleanly.
	_, secondCmd := model.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if !isQuitCmd(secondCmd) {
		t.Fatalf("expected second Ctrl+C while running to force quit")
	}
}

func TestPlainRendererFormatsCandidatesAndErrors(t *testing.T) {
	rep := &report.RunReport{
		SchemaVersion: report.SchemaVersion,
		CreatedAt:     "2026-12-15T04:00:00Z",
		BuiltAt:       "2026-12-14T00:00:00Z",
		Targets: []report.TargetReport{
			{
				Tool:   "codex",
				Name:   "prod",
				Model:  "gpt-5.4",
				Effort: "high",
				Samples: []report.SampleReport{
					{Index: 1, State: "complete", Count: 300, ExpectedCount: 300, ElapsedMs: 2400},
					{Index: 2, State: "truncated", Count: 312, ExpectedCount: 312, ElapsedMs: 3100},
					{Index: 3, State: "complete", Count: 305, ExpectedCount: 305, ElapsedMs: 2200},
				},
				Warnings: []string{"Model metadata fallback used"},
				Analysis: &lmfpd.Analysis{
					Decision:       "scored",
					Prediction:     "gpt-5.4",
					PredictionName: "GPT-5.4",
					Probability:    floatPtr(0.942),
					Results: []lmfpd.AnalysisResult{
						{Model: "gpt-5.4", DisplayName: "GPT-5.4", Score: 0.93, Probability: floatPtr(0.942)},
						{Model: "claude-opus-4.6", DisplayName: "Claude Opus 4.6", Score: 0.65, Probability: floatPtr(0.041)},
						{Model: "gemini-3.1-pro", DisplayName: "Gemini 3.1 Pro", Score: 0.51, Probability: floatPtr(0.012)},
					},
				},
			},
			{
				Tool: "codex",
				Name: "broken",
				Samples: []report.SampleReport{
					{Index: 1, State: "failed", Count: 0, ExpectedCount: 300, ElapsedMs: 400, Error: "HTTP 403 Forbidden (req_xyz_1)"},
					{Index: 2, State: "failed", Count: 0, ExpectedCount: 300, ElapsedMs: 500, Error: "HTTP 403 Forbidden (req_xyz_2)"},
				},
				ErrorGroups: []report.ErrorGroup{
					{
						SampleIndices: []int{1, 2},
						Summary:       "HTTP 403 Forbidden",
						Details: []report.SampleErrorDetail{
							{SampleIndex: 1, Message: "HTTP 403 Forbidden (req_xyz_1)"},
							{SampleIndex: 2, Message: "HTTP 403 Forbidden (req_xyz_2)"},
						},
					},
				},
			},
		},
	}

	var compactBuf bytes.Buffer
	RenderPlainReport(&compactBuf, rep, false)
	compact := compactBuf.String()

	for _, want := range []string{
		"prod",
		"GPT-5.4",
		"94.2%",
		"Claude Opus 4.6",
		"4.1%",
		"Model metadata fallback used",
		"broken",
		"#1, #2",
		"HTTP 403 Forbidden",
		"2026-12-14T00:00:00Z",
		"统计推断",
	} {
		if !strings.Contains(compact, want) {
			t.Errorf("compact plain report missing %q\noutput:\n%s", want, compact)
		}
	}
	if strings.Contains(compact, "req_xyz_1") || strings.Contains(compact, "req_xyz_2") {
		t.Errorf("compact plain report (verbose=false) should not include full raw details\noutput:\n%s", compact)
	}

	var verboseBuf bytes.Buffer
	RenderPlainReport(&verboseBuf, rep, true)
	verbose := verboseBuf.String()
	for _, want := range []string{"req_xyz_1", "req_xyz_2"} {
		if !strings.Contains(verbose, want) {
			t.Errorf("verbose plain report (verbose=true) missing %q\noutput:\n%s", want, verbose)
		}
	}
}

func TestPlainRendererPartialScoringNote(t *testing.T) {
	rep := &report.RunReport{
		SchemaVersion: report.SchemaVersion,
		BuiltAt:       "2026-12-14T00:00:00Z",
		Targets: []report.TargetReport{
			{
				Tool: "claude",
				Name: "default",
				Samples: []report.SampleReport{
					{Index: 1, State: "complete", Count: 300, ExpectedCount: 300, ElapsedMs: 1800},
				},
				Analysis: &lmfpd.Analysis{
					Decision:       "partial",
					Prediction:     "claude-sonnet-4.6",
					PredictionName: "Claude Sonnet 4.6",
					RankingScore:   floatPtr(0.812),
					Results: []lmfpd.AnalysisResult{
						{Model: "claude-sonnet-4.6", DisplayName: "Claude Sonnet 4.6", Score: 0.812},
						{Model: "claude-opus-4.6", DisplayName: "Claude Opus 4.6", Score: 0.701},
					},
				},
			},
		},
	}

	var buf bytes.Buffer
	RenderPlainReport(&buf, rep, false)
	out := buf.String()
	for _, want := range []string{"Claude Sonnet 4.6", "部分评分", "Claude Opus 4.6"} {
		if !strings.Contains(out, want) {
			t.Errorf("partial plain report missing %q\noutput:\n%s", want, out)
		}
	}
}

func TestModelInitSpinnerAndWindowResize(t *testing.T) {
	m := NewModel(nil, nil, "codex", "2026-12-14T00:00:00Z")
	if initCmd := m.Init(); initCmd == nil {
		t.Fatalf("expected non-nil Init cmd for spinner tick even when events channel is nil")
	}

	var model tea.Model = m
	model, _ = model.Update(tea.WindowSizeMsg{Width: 60, Height: 24})

	target := adapter.Target{Tool: "codex", Name: "narrow"}
	model, _ = model.Update(EventMsg{Event: engine.Event{
		Kind:        engine.EventTargetStart,
		TargetIndex: 0,
		Target:      target,
	}})
	model, _ = model.Update(EventMsg{Event: engine.Event{
		Kind:        engine.EventSampleUpdate,
		TargetIndex: 0,
		SampleIndex: 0,
		Target:      target,
		Sample: report.SampleReport{
			Index:         1,
			State:         "streaming",
			Count:         188,
			ExpectedCount: 312,
		},
	}})

	running1 := model.View().Content
	if !strings.Contains(running1, "188/312") || !strings.Contains(running1, "Streaming") {
		t.Errorf("expected live streaming row in view\nview:\n%s", running1)
	}

	model, tickCmd := model.Update(tickMsg{})
	if tickCmd == nil {
		t.Fatalf("expected spinner tick to reschedule while running")
	}

	// Finish with a long error and warning, then verify wrap and tick stop.
	longMsg := "Upstream gateway rejected request because the configured API route does not allow non-interactive codex exec requests (request_id=req_long_wrap_999)"
	tr := report.TargetReport{
		Tool:     "codex",
		Name:     "narrow",
		Warnings: []string{"Codex ignored 1 unrecognized setting"},
		Samples: []report.SampleReport{
			{Index: 1, State: "failed", Count: 0, ExpectedCount: 312, ElapsedMs: 900, Error: longMsg},
		},
		ErrorGroups: []report.ErrorGroup{
			{
				SampleIndices: []int{1},
				Summary:       "Upstream gateway rejected request",
				Details:       []report.SampleErrorDetail{{SampleIndex: 1, Message: longMsg}},
			},
		},
	}
	model, _ = model.Update(DoneMsg{Report: &report.RunReport{
		SchemaVersion: report.SchemaVersion,
		BuiltAt:       "2026-12-14T00:00:00Z",
		Targets:       []report.TargetReport{tr},
	}})

	// Tick after done must not reschedule.
	model, postDoneTick := model.Update(tickMsg{})
	if postDoneTick != nil {
		t.Fatalf("expected nil cmd on tickMsg after done")
	}

	// Expand and check wrapped text preserves tokens and warning is visible.
	model, _ = model.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	expanded := model.View().Content
	for _, want := range []string{"Codex ignored 1 unrecognized setting", "req_long_wrap_999", "#1:"} {
		if !strings.Contains(expanded, want) {
			t.Errorf("expanded narrow view missing %q\nview:\n%s", want, expanded)
		}
	}
}

func TestPlainEventAndIsInteractive(t *testing.T) {
	if IsInteractive(nil) {
		t.Fatalf("expected IsInteractive(nil) == false")
	}

	var buf bytes.Buffer
	target := adapter.Target{Tool: "codex", Name: "alpha"}
	RenderPlainEvent(&buf, engine.Event{
		Kind:        engine.EventTargetStart,
		TargetIndex: 0,
		Target:      target,
	})
	// Streaming event should not spam plain log.
	RenderPlainEvent(&buf, engine.Event{
		Kind:        engine.EventSampleUpdate,
		TargetIndex: 0,
		SampleIndex: 0,
		Target:      target,
		Sample:      report.SampleReport{Index: 1, State: "streaming", Count: 50, ExpectedCount: 300},
	})
	// Complete event should be printed.
	RenderPlainEvent(&buf, engine.Event{
		Kind:        engine.EventSampleUpdate,
		TargetIndex: 0,
		SampleIndex: 0,
		Target:      target,
		Sample:      report.SampleReport{Index: 1, State: "complete", Count: 300, ExpectedCount: 300, ElapsedMs: 2400},
	})

	out := buf.String()
	if strings.Contains(out, "Streaming") {
		t.Errorf("expected RenderPlainEvent to omit streaming intermediate events\noutput:\n%s", out)
	}
	for _, want := range []string{"codex · alpha", "#1", "Complete", "300/300", "(2.4s)"} {
		if !strings.Contains(out, want) {
			t.Errorf("RenderPlainEvent output missing %q\noutput:\n%s", want, out)
		}
	}
}

func TestModelIgnoresStaleEventAfterDoneMsg(t *testing.T) {
	ch := make(chan engine.Event, 1)
	m := NewModel(ch, nil, "codex", "2026-12-14T00:00:00Z")
	target := adapter.Target{Tool: "codex", Name: "prod"}

	doneReport := &report.RunReport{
		SchemaVersion: report.SchemaVersion,
		BuiltAt:       "2026-12-14T00:00:00Z",
		Targets: []report.TargetReport{
			{
				Tool: "codex",
				Name: "prod",
				Samples: []report.SampleReport{
					{Index: 1, State: "complete", Count: 300, ExpectedCount: 300, ElapsedMs: 2100},
					{Index: 2, State: "failed", Count: 0, ExpectedCount: 300, ElapsedMs: 500, Error: "HTTP 502 Bad Gateway"},
				},
				ErrorGroups: []report.ErrorGroup{
					{
						SampleIndices: []int{2},
						Summary:       "HTTP 502 Bad Gateway",
						Details:       []report.SampleErrorDetail{{SampleIndex: 2, Message: "HTTP 502 Bad Gateway (req_stale)"}},
					},
				},
			},
		},
	}

	var model tea.Model = m
	model, _ = model.Update(DoneMsg{Report: doneReport})

	// Deliver stale in-flight streaming updates after DoneMsg.
	model, cmd := model.Update(EventMsg{Event: engine.Event{
		Kind:        engine.EventSampleUpdate,
		TargetIndex: 0,
		SampleIndex: 0,
		Target:      target,
		Sample: report.SampleReport{
			Index:         1,
			State:         "streaming",
			Count:         42,
			ExpectedCount: 300,
		},
	}})
	if cmd != nil {
		t.Fatalf("expected nil cmd for stale EventMsg after done")
	}

	model, cmd = model.Update(EventMsg{Event: engine.Event{
		Kind:        engine.EventSampleUpdate,
		TargetIndex: 0,
		SampleIndex: 1,
		Target:      target,
		Sample: report.SampleReport{
			Index:         2,
			State:         "streaming",
			Count:         17,
			ExpectedCount: 300,
		},
	}})
	if cmd != nil {
		t.Fatalf("expected nil cmd for second stale EventMsg after done")
	}

	content := model.View().Content
	for _, want := range []string{"Complete", "300/300", "Failed", "0/300"} {
		if !strings.Contains(content, want) {
			t.Errorf("settled view missing %q after stale event\nview:\n%s", want, content)
		}
	}
	for _, unwanted := range []string{"Streaming", "42/300", "17/300"} {
		if strings.Contains(content, unwanted) {
			t.Errorf("settled view was overwritten by stale event token %q\nview:\n%s", unwanted, content)
		}
	}
}

func TestModelAutoExitsOnCancelEvenWithCancelledErrorGroup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cancelledReport := &report.RunReport{
		SchemaVersion: report.SchemaVersion,
		BuiltAt:       "2026-12-14T00:00:00Z",
		Targets: []report.TargetReport{
			{
				Tool: "codex",
				Name: "prod",
				Samples: []report.SampleReport{
					{Index: 1, State: "cancelled", Count: 0, ExpectedCount: 300, Error: "Cancelled."},
				},
				Error: "Cancelled.",
				ErrorGroups: []report.ErrorGroup{
					{
						SampleIndices: []int{1},
						Summary:       "Cancelled.",
						Details:       []report.SampleErrorDetail{{SampleIndex: 1, Message: "Cancelled."}},
					},
				},
			},
		},
	}

	t.Run("ctrl+c while running", func(t *testing.T) {
		m := NewModel(nil, cancel, "codex", "2026-12-14T00:00:00Z")
		var model tea.Model = m

		model, cmd := model.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
		if ctx.Err() == nil {
			t.Fatalf("expected ctrl+c to cancel context")
		}
		if isQuitCmd(cmd) {
			t.Fatalf("expected first ctrl+c to wait for engine settlement")
		}

		model, doneCmd := model.Update(DoneMsg{Report: cancelledReport, Cancelled: true})
		if !isQuitCmd(doneCmd) {
			t.Fatalf("expected DoneMsg after cancel to return tea.Quit even with Cancelled ErrorGroup")
		}

		view := model.View().Content
		if strings.Contains(view, "D 展开详情") || strings.Contains(view, "D 收起详情") {
			t.Errorf("cancelled view should not display detail expand footer\nview:\n%s", view)
		}
	})

	t.Run("external context cancel", func(t *testing.T) {
		m := NewModel(nil, nil, "codex", "2026-12-14T00:00:00Z")
		var model tea.Model = m

		model, doneCmd := model.Update(DoneMsg{Report: cancelledReport, Cancelled: true})
		if !isQuitCmd(doneCmd) {
			t.Fatalf("expected DoneMsg with Cancelled=true to return tea.Quit")
		}

		view := model.View().Content
		if strings.Contains(view, "D 展开详情") || strings.Contains(view, "D 收起详情") {
			t.Errorf("externally cancelled view should not display detail expand footer\nview:\n%s", view)
		}
	})
}

func TestDistinctTargetErrorRenderedAlongsideErrorGroups(t *testing.T) {
	distinctErr := "scoring failed: insufficient valid tokens"
	groupSummary := "HTTP 429 Too Many Requests"
	rep := &report.RunReport{
		SchemaVersion: report.SchemaVersion,
		BuiltAt:       "2026-12-14T00:00:00Z",
		Targets: []report.TargetReport{
			{
				Tool: "codex",
				Name: "partial-fail",
				Samples: []report.SampleReport{
					{Index: 1, State: "complete", Count: 10, ExpectedCount: 300, ElapsedMs: 1200},
					{Index: 2, State: "failed", Count: 0, ExpectedCount: 300, ElapsedMs: 400, Error: groupSummary + " (req_429)"},
				},
				Error: distinctErr,
				ErrorGroups: []report.ErrorGroup{
					{
						SampleIndices: []int{2},
						Summary:       groupSummary,
						Details:       []report.SampleErrorDetail{{SampleIndex: 2, Message: groupSummary + " (req_429)"}},
					},
				},
			},
		},
	}

	m := NewModel(nil, nil, "codex", "2026-12-14T00:00:00Z")
	var model tea.Model = m
	model, _ = model.Update(DoneMsg{Report: rep})

	tuiView := model.View().Content
	for _, want := range []string{distinctErr, "#2 · " + groupSummary} {
		if !strings.Contains(tuiView, want) {
			t.Errorf("Bubble Tea view missing %q\nview:\n%s", want, tuiView)
		}
	}

	var plainBuf bytes.Buffer
	RenderPlainReport(&plainBuf, rep, false)
	plainOut := plainBuf.String()
	for _, want := range []string{"错误: " + distinctErr, "#2 · " + groupSummary} {
		if !strings.Contains(plainOut, want) {
			t.Errorf("plain report missing %q\noutput:\n%s", want, plainOut)
		}
	}
}

func TestRunInteractiveNilRunFn(t *testing.T) {
	rep, err := RunInteractive(context.Background(), nil, "codex", "2026-12-14T00:00:00Z")
	if err == nil {
		t.Fatalf("expected error when runFn is nil")
	}
	if rep != nil {
		t.Fatalf("expected nil report when runFn is nil, got %+v", rep)
	}
	if !strings.Contains(err.Error(), "runFn is nil") {
		t.Errorf("unexpected error message: %v", err)
	}
}

func TestNotModelHintRenderedInTUIAndPlain(t *testing.T) {
	rep := &report.RunReport{
		SchemaVersion: report.SchemaVersion,
		BuiltAt:       "2026-12-14T00:00:00Z",
		Targets: []report.TargetReport{
			{
				Tool: "codex",
				Name: "my-provider",
				Samples: []report.SampleReport{
					{Index: 1, State: "complete", Count: 300, ExpectedCount: 300, ElapsedMs: 3000},
				},
				Analysis: &lmfpd.Analysis{
					Decision:       "not_model",
					PredictionName: "Not a model reply",
					Evidence: lmfpd.Evidence{
						Reason: "Program-generated numbers often do this.",
					},
				},
			},
		},
	}

	m := NewModel(nil, nil, "codex", "2026-12-14T00:00:00Z")
	var model tea.Model = m
	model, _ = model.Update(DoneMsg{Report: rep})

	if !strings.Contains(model.View().Content, "-e low") {
		t.Errorf("expected not_model effort hint in TUI view, got:\n%s", model.View().Content)
	}

	var plainBuf bytes.Buffer
	RenderPlainReport(&plainBuf, rep, false)
	if !strings.Contains(plainBuf.String(), "-e low") {
		t.Errorf("expected not_model effort hint in plain output, got:\n%s", plainBuf.String())
	}
}
