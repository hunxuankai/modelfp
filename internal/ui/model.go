package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/hunxuankai/modelfp/internal/adapter"
	"github.com/hunxuankai/modelfp/internal/engine"
	"github.com/hunxuankai/modelfp/internal/report"
)

const (
	defaultTermWidth = 100
	spinnerInterval  = 120 * time.Millisecond
	disclaimerText   = "模型指纹仅反映参考库内的统计推断，不构成身份证明"
	notModelHint     = "高推理档位（如 max / high）易触发此判定，可尝试加 -e low 重测"
)

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// EventMsg wraps a live engine.Event delivered into the Bubble Tea update loop.
type EventMsg struct {
	Event engine.Event
}

// DoneMsg notifies the Bubble Tea model that the background detection run completed.
type DoneMsg struct {
	Report    *report.RunReport
	Err       error
	Cancelled bool
}

type tickMsg time.Time

type targetView struct {
	target  adapter.Target
	samples []report.SampleReport
	report  *report.TargetReport
}

// Model implements the Bubble Tea v2 dynamic inline UI for modelfp detection runs.
type Model struct {
	events      <-chan engine.Event
	cancel      context.CancelFunc
	toolLabel   string
	builtAt     string
	targets     []targetView
	done        bool
	cancelled   bool
	runErr      error
	finalReport *report.RunReport
	expanded    bool
	spinnerIdx  int
	width       int
}

// NewModel constructs a Bubble Tea v2 inline UI model for live detection events.
func NewModel(events <-chan engine.Event, cancel context.CancelFunc, toolLabel, builtAt string) Model {
	return Model{
		events:    events,
		cancel:    cancel,
		toolLabel: strings.TrimSpace(toolLabel),
		builtAt:   strings.TrimSpace(builtAt),
		width:     defaultTermWidth,
	}
}

func waitEventCmd(ch <-chan engine.Event) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return nil
		}
		return EventMsg{Event: ev}
	}
}

func spinnerTickCmd() tea.Cmd {
	return tea.Tick(spinnerInterval, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}

// Init subscribes to engine events (if provided) and starts the progress spinner tick.
func (m Model) Init() tea.Cmd {
	return tea.Batch(waitEventCmd(m.events), spinnerTickCmd())
}

// Update handles terminal resize, spinner ticks, live engine events, completion, and keys.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Width > 0 {
			m.width = msg.Width
		}
		return m, nil

	case tickMsg:
		if m.done {
			return m, nil
		}
		m.spinnerIdx = (m.spinnerIdx + 1) % len(spinnerFrames)
		return m, spinnerTickCmd()

	case EventMsg:
		if m.done {
			return m, nil
		}
		ev := msg.Event
		switch ev.Kind {
		case engine.EventTargetStart:
			if tv := m.ensureTarget(ev.TargetIndex); tv != nil {
				tv.target = ev.Target
			}

		case engine.EventSampleUpdate:
			if tv := m.ensureTarget(ev.TargetIndex); tv != nil {
				if tv.target.Name == "" && ev.Target.Name != "" {
					tv.target = ev.Target
				}
				if ev.SampleIndex >= 0 {
					for len(tv.samples) <= ev.SampleIndex {
						tv.samples = append(tv.samples, report.SampleReport{Index: len(tv.samples) + 1})
					}
					tv.samples[ev.SampleIndex] = ev.Sample
				}
			}

		case engine.EventTargetDone:
			if tv := m.ensureTarget(ev.TargetIndex); tv != nil {
				if tv.target.Name == "" && ev.Target.Name != "" {
					tv.target = ev.Target
				}
				if ev.TargetReport != nil {
					tr := *ev.TargetReport
					tv.report = &tr
					if len(tr.Samples) > 0 {
						samples := make([]report.SampleReport, len(tr.Samples))
						copy(samples, tr.Samples)
						tv.samples = samples
					}
				}
			}

		case engine.EventRunDone:
			m.done = true
			m.applyRunReport(ev.RunReport)
			if m.cancelled || !m.hasInspectableErrors() {
				return m, tea.Quit
			}
			return m, nil
		}

		if !m.done {
			return m, waitEventCmd(m.events)
		}
		return m, nil

	case DoneMsg:
		m.done = true
		m.cancelled = m.cancelled || msg.Cancelled
		m.applyRunReport(msg.Report)
		if msg.Err != nil {
			m.runErr = msg.Err
		}
		if m.cancelled || !m.hasInspectableErrors() {
			return m, tea.Quit
		}
		return m, nil

	case tea.KeyPressMsg:
		key := msg.String()
		if !m.done {
			if key == "ctrl+c" {
				if m.cancelled {
					return m, tea.Quit
				}
				m.cancelled = true
				if m.cancel != nil {
					m.cancel()
				}
			}
			return m, nil
		}

		switch key {
		case "d", "D":
			if m.hasInspectableErrors() {
				m.expanded = !m.expanded
			}
			return m, nil
		case "enter", "q", "Q", "esc", "ctrl+c":
			return m, tea.Quit
		}
	}

	return m, nil
}

func (m *Model) ensureTarget(idx int) *targetView {
	if idx < 0 {
		return nil
	}
	for len(m.targets) <= idx {
		m.targets = append(m.targets, targetView{})
	}
	return &m.targets[idx]
}

func (m *Model) applyRunReport(r *report.RunReport) {
	if r == nil {
		return
	}
	m.finalReport = r
	if m.builtAt == "" && strings.TrimSpace(r.BuiltAt) != "" {
		m.builtAt = strings.TrimSpace(r.BuiltAt)
	}
	for i := range r.Targets {
		tr := r.Targets[i]
		tv := m.ensureTarget(i)
		if tv.target.Tool == "" {
			tv.target.Tool = tr.Tool
		}
		if tv.target.Name == "" {
			tv.target.Name = tr.Name
		}
		if tv.target.Profile == "" {
			tv.target.Profile = tr.Profile
		}
		if len(tr.Samples) > 0 {
			samples := make([]report.SampleReport, len(tr.Samples))
			copy(samples, tr.Samples)
			tv.samples = samples
		}
		trCopy := tr
		tv.report = &trCopy
	}
}

func (m Model) hasInspectableErrors() bool {
	for _, tv := range m.targets {
		if tv.report != nil && len(tv.report.ErrorGroups) > 0 {
			return true
		}
	}
	if m.finalReport != nil {
		for i := range m.finalReport.Targets {
			if len(m.finalReport.Targets[i].ErrorGroups) > 0 {
				return true
			}
		}
	}
	return false
}

// View renders the dynamic-height inline terminal view (AltScreen = false).
func (m Model) View() tea.View {
	var b strings.Builder

	for i, tv := range m.targets {
		if i > 0 {
			b.WriteString("\n")
		}
		m.renderTarget(&b, tv)
	}

	if m.runErr != nil {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(styleErr.Render("× " + m.runErr.Error()))
		b.WriteString("\n")
	}

	if !m.done && m.cancelled {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(styleWarn.Render("正在取消未完成的采样…（再次按 Ctrl+C 强制退出）"))
		b.WriteString("\n")
	}

	if m.done {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(styleDim.Render(formatFooterMeta(m.effectiveBuiltAt())))
		b.WriteString("\n")

		if !m.cancelled && m.hasInspectableErrors() {
			if m.expanded {
				b.WriteString(styleDim.Render("D 收起详情 · Enter / Q 退出"))
			} else {
				b.WriteString(styleDim.Render("D 展开详情 · Enter / Q 退出"))
			}
			b.WriteString("\n")
		}
	}

	v := tea.NewView(b.String())
	v.AltScreen = false
	return v
}

func (m Model) effectiveBuiltAt() string {
	if m.builtAt != "" {
		return m.builtAt
	}
	if m.finalReport != nil {
		return strings.TrimSpace(m.finalReport.BuiltAt)
	}
	return ""
}

func (m Model) renderTarget(b *strings.Builder, tv targetView) {
	tool := tv.target.Tool
	if tool == "" && tv.report != nil {
		tool = tv.report.Tool
	}
	if tool == "" {
		tool = m.toolLabel
	}
	name := tv.target.Name
	if name == "" && tv.report != nil {
		name = tv.report.Name
	}
	var modelName, effort string
	if tv.report != nil {
		modelName = tv.report.Model
		effort = tv.report.Effort
	}

	header := formatTargetHeader(tool, name, modelName, effort)
	b.WriteString(styleHeader.Render(header))
	b.WriteString("\n")

	for idx, s := range tv.samples {
		b.WriteString(m.renderSampleRow(idx, s))
		b.WriteString("\n")
	}

	if tv.report == nil {
		return
	}

	if tv.report.Analysis != nil {
		m.renderAnalysis(b, tv.report.Analysis)
	}
	if tv.report.Error != "" && (len(tv.report.ErrorGroups) == 0 || tv.report.Error != tv.report.ErrorGroups[0].Summary) {
		b.WriteString("  " + styleErr.Render("× "+tv.report.Error) + "\n")
	}

	for _, w := range tv.report.Warnings {
		if strings.TrimSpace(w) == "" {
			continue
		}
		b.WriteString("  " + styleWarn.Render("! "+w) + "\n")
	}

	for _, g := range tv.report.ErrorGroups {
		idxLabel := report.FormatSampleIndices(g.SampleIndices)
		summaryLine := g.Summary
		if idxLabel != "" {
			summaryLine = idxLabel + " · " + g.Summary
		}
		b.WriteString("  " + styleErr.Render("× "+summaryLine) + "\n")

		if m.expanded {
			availWidth := m.width - 4
			if availWidth < 40 {
				availWidth = 40
			}
			for _, d := range g.Details {
				prefix := fmt.Sprintf("#%d: ", d.SampleIndex)
				wrapped := wrapPrefixedText(prefix, d.Message, availWidth)
				b.WriteString(styleDetail.Render(wrapped) + "\n")
			}
		}
	}
}

func (m Model) renderSampleRow(fallbackIdx int, s report.SampleReport) string {
	num := s.Index
	if num <= 0 {
		num = fallbackIdx + 1
	}

	spinner := spinnerFrames[m.spinnerIdx%len(spinnerFrames)]
	var status string
	switch strings.ToLower(strings.TrimSpace(s.State)) {
	case "queued", "":
		status = styleDim.Render("· Queued   ")
	case "waiting":
		status = styleDim.Render(spinner + " Waiting  ")
	case "streaming":
		status = styleHeader.Render(spinner + " Streaming")
	case "complete":
		status = styleOK.Render("✓ Complete ")
	case "truncated":
		status = styleWarn.Render("! Truncated")
	case "failed":
		status = styleErr.Render("× Failed   ")
	case "cancelled":
		status = styleDim.Render("× Cancelled")
	default:
		status = styleDim.Render(fmt.Sprintf("%-11s", s.State))
	}

	countStr := formatSampleCount(s.Count, s.ExpectedCount)
	row := fmt.Sprintf("  #%-2d %s  %-9s", num, status, countStr)
	if s.ElapsedMs > 0 {
		row += " " + styleDim.Render(fmt.Sprintf("(%.1fs)", float64(s.ElapsedMs)/1000.0))
	}
	return strings.TrimRight(row, " ")
}

func (m Model) renderAnalysis(b *strings.Builder, a *lmfpd.Analysis) {
	if a == nil {
		return
	}
	pred := analysisPredictionLabel(a)
	switch {
	case a.Decision == "not_model" || a.Decision == "unscorable":
		b.WriteString("  " + styleWarn.Render("结果: "+pred) + "\n")
		if reason := strings.TrimSpace(a.Evidence.Reason); reason != "" {
			b.WriteString("  " + styleDim.Render(reason) + "\n")
		}
		if a.Decision == "not_model" {
			b.WriteString("  " + styleWarn.Render("提示: "+notModelHint) + "\n")
		}
	case a.Probability != nil:
		pct := fmt.Sprintf("%.1f%%", *a.Probability*100)
		b.WriteString("  " + styleOK.Render("预测: "+pred) + "  " + styleAccent.Render(pct) + "\n")
	default:
		note := "部分评分"
		if a.RankingScore != nil {
			note = fmt.Sprintf("部分评分 · %.3f", *a.RankingScore)
		}
		b.WriteString("  " + styleOK.Render("预测: "+pred) + "  " + styleWarn.Render("("+note+")") + "\n")
	}

	if runners := formatRunnerUps(a.Results, 3); runners != "" {
		b.WriteString("  " + styleDim.Render("次选: "+runners) + "\n")
	}
}

// RunInteractive executes runFn with a live Bubble Tea v2 dynamic inline UI,
// returning the completed report and any error from runFn or the terminal UI.
func RunInteractive(
	ctx context.Context,
	runFn func(ctx context.Context, onEvent func(engine.Event)) (*report.RunReport, error),
	toolLabel, builtAt string,
) (*report.RunReport, error) {
	if runFn == nil {
		return nil, errors.New("runFn is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	events := make(chan engine.Event, 64)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	p := tea.NewProgram(NewModel(events, cancel, toolLabel, builtAt))

	progDone := make(chan struct{})
	runDone := make(chan struct{})

	var (
		runReport *report.RunReport
		runErr    error
	)

	go func() {
		defer close(runDone)
		defer close(events)

		onEvent := func(ev engine.Event) {
			select {
			case events <- ev:
			case <-progDone:
			}
		}

		runReport, runErr = runFn(runCtx, onEvent)

		select {
		case <-progDone:
		default:
			p.Send(DoneMsg{Report: runReport, Err: runErr, Cancelled: runCtx.Err() != nil})
		}
	}()

	finalModel, progErr := p.Run()
	if m, ok := finalModel.(Model); !ok || !m.done || m.cancelled {
		cancel()
	}
	close(progDone)
	<-runDone

	if runErr != nil {
		return runReport, runErr
	}
	if progErr != nil {
		return runReport, progErr
	}
	return runReport, nil
}

func formatTargetHeader(tool, name, modelName, effort string) string {
	var parts []string
	if t := strings.TrimSpace(tool); t != "" {
		parts = append(parts, t)
	}
	if n := strings.TrimSpace(name); n != "" {
		parts = append(parts, n)
	}
	title := strings.Join(parts, " · ")
	if title == "" {
		title = "default"
	}

	var meta []string
	if m := strings.TrimSpace(modelName); m != "" {
		meta = append(meta, "model="+m)
	}
	if e := strings.TrimSpace(effort); e != "" {
		meta = append(meta, "effort="+e)
	}
	if len(meta) > 0 {
		title += " (" + strings.Join(meta, ", ") + ")"
	}
	return title
}

func formatSampleCount(count, expected int) string {
	if expected > 0 {
		return fmt.Sprintf("%d/%d", count, expected)
	}
	return fmt.Sprintf("%d", count)
}

func analysisPredictionLabel(a *lmfpd.Analysis) string {
	if a == nil {
		return ""
	}
	if s := strings.TrimSpace(a.PredictionName); s != "" {
		return s
	}
	if s := strings.TrimSpace(a.Prediction); s != "" {
		return s
	}
	if len(a.Results) > 0 {
		if s := strings.TrimSpace(a.Results[0].DisplayName); s != "" {
			return s
		}
		if s := strings.TrimSpace(a.Results[0].Model); s != "" {
			return s
		}
	}
	switch a.Decision {
	case "not_model":
		return "非模型输出"
	case "unscorable":
		return "无法评分"
	default:
		return "未知"
	}
}

func formatRunnerUps(results []lmfpd.AnalysisResult, maxCount int) string {
	if len(results) <= 1 || maxCount <= 0 {
		return ""
	}
	limit := len(results)
	if limit > 1+maxCount {
		limit = 1 + maxCount
	}
	parts := make([]string, 0, limit-1)
	for i := 1; i < limit; i++ {
		r := results[i]
		name := strings.TrimSpace(r.DisplayName)
		if name == "" {
			name = strings.TrimSpace(r.Model)
		}
		if name == "" {
			continue
		}
		if r.Probability != nil {
			parts = append(parts, fmt.Sprintf("%s %.1f%%", name, *r.Probability*100))
		} else {
			parts = append(parts, fmt.Sprintf("%s (%.3f)", name, r.Score))
		}
	}
	return strings.Join(parts, " · ")
}

func formatFooterMeta(builtAt string) string {
	if strings.TrimSpace(builtAt) != "" {
		return fmt.Sprintf("指纹库: %s · %s", strings.TrimSpace(builtAt), disclaimerText)
	}
	return disclaimerText
}

// wrapPrefixedText wraps a prefixed multi-line message to maxWidth runes per line
// without truncating or discarding any characters.
func wrapPrefixedText(prefix, text string, maxWidth int) string {
	if maxWidth <= 0 {
		return prefix + text
	}
	lines := strings.Split(text, "\n")
	var out []string
	indent := strings.Repeat(" ", utf8.RuneCountInString(prefix))

	for i, rawLine := range lines {
		linePrefix := prefix
		if i > 0 {
			linePrefix = indent
		}
		avail := maxWidth - utf8.RuneCountInString(linePrefix)
		if avail < 20 {
			avail = 20
		}
		wrapped := wrapSingleLine(rawLine, avail)
		for j, segment := range wrapped {
			if j == 0 {
				out = append(out, linePrefix+segment)
			} else {
				out = append(out, indent+segment)
			}
		}
	}
	return strings.Join(out, "\n")
}

func wrapSingleLine(line string, width int) []string {
	runes := []rune(line)
	if len(runes) <= width || width <= 0 {
		return []string{line}
	}
	var out []string
	for len(runes) > width {
		splitAt := width
		// Try to break at a space within the second half of the line.
		for i := width; i > width/2; i-- {
			if runes[i] == ' ' {
				splitAt = i
				break
			}
		}
		out = append(out, strings.TrimRight(string(runes[:splitAt]), " "))
		rest := runes[splitAt:]
		for len(rest) > 0 && rest[0] == ' ' {
			rest = rest[1:]
		}
		runes = rest
	}
	if len(runes) > 0 {
		out = append(out, string(runes))
	}
	return out
}
