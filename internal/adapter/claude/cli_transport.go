package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/hunxuankai/modelfp/internal/adapter"
	"github.com/hunxuankai/modelfp/internal/report"
)

var _ adapter.Transport = (*CLITransport)(nil)

// CLITransport executes fingerprint challenges via `claude -p --output-format stream-json`.
type CLITransport struct {
	Binary    string
	ExtraArgs []string
}

func (t *CLITransport) Name() string {
	return "cli"
}

type claudeEvent struct {
	Type      string             `json:"type"`
	Subtype   string             `json:"subtype"`
	SessionID string             `json:"session_id"`
	IsError   bool               `json:"is_error"`
	Result    json.RawMessage    `json:"result"`
	Errors    []string           `json:"errors"`
	Message   json.RawMessage    `json:"message"`
	Event     *claudeStreamEvent `json:"event"`
	Error     json.RawMessage    `json:"error"`
}

type claudeAssistantMessage struct {
	Content []claudeContentBlock `json:"content"`
}

type claudeContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type claudeStreamEvent struct {
	Type  string            `json:"type"`
	Delta *claudeEventDelta `json:"delta"`
}

type claudeEventDelta struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type claudeErrorObject struct {
	Message string `json:"message"`
}

func cloneSampleProgress(p adapter.SampleProgress) adapter.SampleProgress {
	if p.FirstByteMs != nil {
		v := *p.FirstByteMs
		p.FirstByteMs = &v
	}
	return p
}

func unmarshalJSONString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

func extractAssistantText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var msg claudeAssistantMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return ""
	}
	var parts []string
	for _, block := range msg.Content {
		if block.Type == "text" && block.Text != "" {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func extractErrorEventMessage(ev claudeEvent) string {
	if len(ev.Error) > 0 {
		var obj claudeErrorObject
		if err := json.Unmarshal(ev.Error, &obj); err == nil && strings.TrimSpace(obj.Message) != "" {
			return obj.Message
		}
		if s, ok := unmarshalJSONString(ev.Error); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	if s, ok := unmarshalJSONString(ev.Message); ok && strings.TrimSpace(s) != "" {
		return s
	}
	return ""
}

func (t *CLITransport) RunSample(
	ctx context.Context,
	target adapter.Target,
	challenge lmfpd.Challenge,
	opts adapter.SampleOptions,
	onUpdate func(adapter.SampleProgress),
) adapter.SampleProgress {
	if t == nil {
		failed := adapter.SampleProgress{
			State:         "failed",
			ExpectedCount: challenge.ExpectedCount,
			Transport:     "cli",
			Error:         "Claude CLI transport is nil.",
		}
		if onUpdate != nil {
			onUpdate(failed)
		}
		return failed
	}

	started := time.Now()
	sample := adapter.SampleProgress{
		State:         "waiting",
		ExpectedCount: challenge.ExpectedCount,
		Transport:     "cli",
	}

	emit := func() {
		if onUpdate != nil {
			onUpdate(cloneSampleProgress(sample))
		}
	}
	finish := func() adapter.SampleProgress {
		sample.ElapsedMs = time.Since(started).Milliseconds()
		emit()
		return cloneSampleProgress(sample)
	}

	emit()

	if ctx.Err() != nil {
		sample.State = "cancelled"
		sample.Error = "Cancelled."
		return finish()
	}

	bin := t.Binary
	if opts.Extra != nil {
		if override := strings.TrimSpace(opts.Extra["claude_bin"]); override != "" {
			bin = override
		}
	}
	exe, err := ResolveExecutable(bin)
	if err != nil {
		sample.State = "failed"
		sample.Error = report.RedactSecrets(report.CleanText(err.Error()))
		return finish()
	}

	settingsPath := ""
	if target.Profile != "" {
		validated, err := ValidateSettingsFile(target.Profile)
		if err != nil {
			sample.State = "failed"
			sample.Error = report.RedactSecrets(report.CleanText(err.Error()))
			return finish()
		}
		settingsPath = validated
	}

	tempDir, err := os.MkdirTemp("", "modelfp-claude-*")
	if err != nil {
		sample.State = "failed"
		sample.Error = report.RedactSecrets(report.CleanText(fmt.Sprintf("Failed to create temp directory: %v", err)))
		return finish()
	}
	defer os.RemoveAll(tempDir)

	args := make([]string, 0, len(t.ExtraArgs)+16)
	args = append(args, t.ExtraArgs...)
	args = append(args,
		"-p",
		"--output-format", "stream-json",
		"--verbose",
		"--no-session-persistence",
		"--tools", "",
	)
	if settingsPath != "" {
		args = append(args, "--settings", settingsPath)
	}
	if opts.Model != "" {
		args = append(args, "--model", opts.Model)
	}
	if opts.Effort != "" {
		args = append(args, "--effort", opts.Effort)
	}
	if opts.Extra != nil && strings.EqualFold(strings.TrimSpace(opts.Extra["bare"]), "true") {
		args = append(args, "--bare")
	}

	if ctx.Err() != nil {
		sample.State = "cancelled"
		sample.Error = "Cancelled."
		return finish()
	}

	runCtx := ctx
	var cancelRun context.CancelFunc
	if opts.Timeout > 0 {
		runCtx, cancelRun = context.WithTimeout(ctx, opts.Timeout)
		defer cancelRun()
	}

	cmd := exec.CommandContext(runCtx, exe, args...)
	cmd.Dir = tempDir
	cmd.WaitDelay = 2 * time.Second
	cmd.Stdin = strings.NewReader(challenge.Prompt)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		sample.State = "failed"
		sample.Error = report.RedactSecrets(report.CleanText(fmt.Sprintf("Failed to open claude stdout: %v", err)))
		return finish()
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		sample.State = "failed"
		sample.Error = report.RedactSecrets(report.CleanText(fmt.Sprintf("Failed to open claude stderr: %v", err)))
		return finish()
	}

	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			sample.State = "cancelled"
			sample.Error = "Cancelled."
			return finish()
		}
		sample.State = "failed"
		sample.Error = report.RedactSecrets(report.CleanText(fmt.Sprintf("Failed to start claude: %v", err)))
		return finish()
	}

	var stderrBuf bytes.Buffer
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_, _ = io.Copy(&stderrBuf, stderrPipe)
	}()

	var (
		finalText     string
		assistantText string
		deltaBuf      strings.Builder
		errs          []string
		nonJSONLines  []string
	)

	recordFirstByte := func() {
		if sample.FirstByteMs == nil {
			ms := time.Since(started).Milliseconds()
			sample.FirstByteMs = &ms
		}
	}

	emitStreaming := func(text string) {
		recordFirstByte()
		sample.RawText = text
		sample.Text = text
		sample.Count = len(lmfpd.ParseNumbers(text))
		sample.State = "streaming"
		sample.ElapsedMs = time.Since(started).Milliseconds()
		emit()
	}

	scanner := bufio.NewScanner(stdoutPipe)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		var ev claudeEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			if cleaned := report.CleanText(line); cleaned != "" {
				nonJSONLines = append(nonJSONLines, cleaned)
			}
			continue
		}

		if ev.SessionID != "" {
			sample.TransportSessionID = ev.SessionID
		}

		switch ev.Type {
		case "assistant":
			if text := extractAssistantText(ev.Message); text != "" {
				assistantText = text
				emitStreaming(assistantText)
			}
		case "stream_event":
			if ev.Event != nil &&
				ev.Event.Type == "content_block_delta" &&
				ev.Event.Delta != nil &&
				ev.Event.Delta.Type == "text_delta" &&
				ev.Event.Delta.Text != "" {
				deltaBuf.WriteString(ev.Event.Delta.Text)
				emitStreaming(deltaBuf.String())
			}
		case "result":
			resultStr, _ := unmarshalJSONString(ev.Result)
			if ev.IsError {
				added := false
				if cleaned := report.CleanText(resultStr); cleaned != "" {
					errs = append(errs, cleaned)
					added = true
				}
				for _, e := range ev.Errors {
					if cleaned := report.CleanText(e); cleaned != "" {
						errs = append(errs, cleaned)
						added = true
					}
				}
				if !added {
					errs = append(errs, "Claude CLI returned an error result.")
				}
			} else if resultStr != "" {
				finalText = resultStr
				recordFirstByte()
			}
		case "error":
			msg := extractErrorEventMessage(ev)
			if msg == "" {
				msg = "Claude CLI reported an error."
			}
			errs = append(errs, report.CleanText(msg))
		}
	}
	if scanErr := scanner.Err(); scanErr != nil {
		errs = append(errs, fmt.Sprintf("Failed reading claude stdout: %v", scanErr))
		_, _ = io.Copy(io.Discard, stdoutPipe)
	}

	<-stderrDone
	waitErr := cmd.Wait()
	timedOut := ctx.Err() == nil && opts.Timeout > 0 && errors.Is(runCtx.Err(), context.DeadlineExceeded)

	if ctx.Err() != nil {
		sample.State = "cancelled"
		sample.Error = "Cancelled."
		return finish()
	}
	if timedOut {
		sample.State = "failed"
		sample.Error = fmt.Sprintf("Timed out after %.0fs waiting for claude.", opts.Timeout.Seconds())
		return finish()
	}

	if finalText == "" && len(errs) == 0 {
		if assistantText != "" {
			finalText = assistantText
		} else if deltaBuf.Len() > 0 {
			finalText = deltaBuf.String()
		}
	}

	numbers := lmfpd.ParseNumbers(finalText)
	sample.RawText = finalText
	sample.Text = finalText
	sample.Count = len(numbers)

	stderrText := report.CleanText(stderrBuf.String())
	if len(errs) == 0 && (waitErr != nil || finalText == "") {
		if stderrText != "" {
			errs = append(errs, stderrText)
		} else if len(nonJSONLines) > 0 {
			errs = append(errs, strings.Join(nonJSONLines, "\n"))
		}
		if finalText == "" {
			errs = append(errs, "Claude CLI returned no final result.")
		}
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			errs = append(errs, fmt.Sprintf("claude exited with status %d.", exitErr.ExitCode()))
		} else {
			errs = append(errs, fmt.Sprintf("claude failed: %v.", waitErr))
		}
	}
	if len(errs) > 0 {
		deduped := report.DeduplicateReconnectLines(errs)
		sample.State = "failed"
		sample.Error = report.RedactSecrets(report.CleanText(strings.Join(deduped, " ")))
		return finish()
	}

	text, count, state, finalErr := adapter.FinalizeNumbers(numbers, finalText, challenge.ExpectedCount, opts.Strict)
	sample.Text = text
	sample.RawText = finalText
	sample.Count = count
	sample.State = state
	if finalErr != nil {
		sample.Error = report.RedactSecrets(report.CleanText(finalErr.Error()))
	}
	return finish()
}
