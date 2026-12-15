package codex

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
	"regexp"
	"runtime"
	"strings"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/hunxuankai/modelfp/internal/adapter"
	"github.com/hunxuankai/modelfp/internal/report"
)

var (
	reMetadataFallback = regexp.MustCompile("^Model metadata for `[^`\\r\\n]+` not found\\. Defaulting to fallback metadata; this can degrade performance and cause issues\\.$")
	reIgnoredSettings  = regexp.MustCompile(`^(Codex is ignoring \d+ unrecognized configuration settings?\. Check for typos or deprecated settings\.)(?:\r?\n|$)`)
	reConfigError      = regexp.MustCompile(`Error loading config\.toml:\s*([^\r\n]+\.toml):(\d+):(\d+): ([^\r\n]+)`)
)

var _ adapter.Transport = (*CLITransport)(nil)

// CLITransport executes fingerprint challenges via the official `codex exec --json --ephemeral` CLI.
type CLITransport struct {
	Binary    string
	ExtraArgs []string
}

func (t *CLITransport) Name() string {
	return "cli"
}

type codexEvent struct {
	Type     string          `json:"type"`
	ThreadID string          `json:"thread_id"`
	Message  string          `json:"message"`
	Error    *codexEventErr  `json:"error"`
	Item     *codexEventItem `json:"item"`
}

type codexEventErr struct {
	Message string `json:"message"`
}

type codexEventItem struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	Message string `json:"message"`
}

func cloneSampleProgress(p adapter.SampleProgress) adapter.SampleProgress {
	if p.FirstByteMs != nil {
		v := *p.FirstByteMs
		p.FirstByteMs = &v
	}
	return p
}

func buildCommandEnv() []string {
	env := os.Environ()
	if os.Getenv("CODEX_HOME") == "" {
		return env
	}
	targetVal := "CODEX_HOME=" + CodexHome()
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, kv := range env {
		if idx := strings.IndexByte(kv, '='); idx > 0 {
			key := kv[:idx]
			if key == "CODEX_HOME" || (runtime.GOOS == "windows" && strings.EqualFold(key, "CODEX_HOME")) {
				if !replaced {
					out = append(out, targetVal)
					replaced = true
				}
				continue
			}
		}
		out = append(out, kv)
	}
	if !replaced {
		out = append(out, targetVal)
	}
	return out
}

func (t *CLITransport) RunSample(
	ctx context.Context,
	target adapter.Target,
	challenge lmfpd.Challenge,
	opts adapter.SampleOptions,
	onUpdate func(adapter.SampleProgress),
) adapter.SampleProgress {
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
		if override := strings.TrimSpace(opts.Extra["codex_bin"]); override != "" {
			bin = override
		}
	}
	exe, err := ResolveExecutable(bin)
	if err != nil {
		sample.State = "failed"
		sample.Error = report.RedactSecrets(report.CleanText(err.Error()))
		return finish()
	}

	if target.Profile != "" {
		if err := checkProfile(target.Profile); err != nil {
			sample.State = "failed"
			sample.Error = report.RedactSecrets(report.CleanText(err.Error()))
			return finish()
		}
	}

	tempDir, err := os.MkdirTemp("", "modelfp-codex-*")
	if err != nil {
		sample.State = "failed"
		sample.Error = report.RedactSecrets(report.CleanText(fmt.Sprintf("Failed to create temp directory: %v", err)))
		return finish()
	}
	defer os.RemoveAll(tempDir)

	args := make([]string, 0, len(t.ExtraArgs)+22)
	args = append(args, t.ExtraArgs...)
	args = append(args,
		"exec",
		"--json",
		"--ephemeral",
		"--skip-git-repo-check",
		"--sandbox", "read-only",
		"--color", "never",
		"--cd", tempDir,
		"--disable", "shell_tool",
		"-c", "tools.web_search=false",
	)
	if target.Profile != "" {
		args = append(args, "--profile="+target.Profile)
	}
	if opts.Model != "" {
		args = append(args, "--model", opts.Model)
	}
	if opts.Effort != "" {
		args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", opts.Effort))
	}
	args = append(args, "-")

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
	cmd.Env = buildCommandEnv()
	cmd.Stdin = strings.NewReader(challenge.Prompt)
	cmd.WaitDelay = 2 * time.Second

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		sample.State = "failed"
		sample.Error = report.RedactSecrets(report.CleanText(fmt.Sprintf("Failed to open codex exec stdout: %v", err)))
		return finish()
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		sample.State = "failed"
		sample.Error = report.RedactSecrets(report.CleanText(fmt.Sprintf("Failed to open codex exec stderr: %v", err)))
		return finish()
	}

	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			sample.State = "cancelled"
			sample.Error = "Cancelled."
			return finish()
		}
		sample.State = "failed"
		sample.Error = report.RedactSecrets(report.CleanText(fmt.Sprintf("Failed to start codex exec: %v", err)))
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
		turnStarted   bool
		turnCompleted bool
		errs          []string
		warnings      []string
		warningSeen   = make(map[string]struct{})
	)

	scanner := bufio.NewScanner(stdoutPipe)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		var ev codexEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			errs = append(errs, fmt.Sprintf("Invalid JSON on stdout line %d.", lineNum))
			continue
		}

		switch ev.Type {
		case "thread.started":
			if ev.ThreadID != "" {
				sample.TransportSessionID = ev.ThreadID
			}
		case "turn.started":
			turnStarted = true
		case "turn.completed":
			turnCompleted = true
		case "turn.failed":
			msg := "Codex CLI turn failed."
			if ev.Error != nil && ev.Error.Message != "" {
				msg = ev.Error.Message
			}
			errs = append([]string{report.CleanText(msg)}, errs...)
		case "error":
			msg := "Codex CLI reported an error."
			if ev.Message != "" {
				msg = ev.Message
			}
			errs = append(errs, report.CleanText(msg))
		case "item.completed":
			if ev.Item == nil {
				errs = append(errs, "Unexpected Codex CLI item type: missing.")
				continue
			}
			switch ev.Item.Type {
			case "agent_message":
				finalText = ev.Item.Text
				if sample.FirstByteMs == nil {
					ms := time.Since(started).Milliseconds()
					sample.FirstByteMs = &ms
				}
				sample.RawText = finalText
				sample.Text = finalText
				sample.Count = len(lmfpd.ParseNumbers(finalText))
				sample.State = "streaming"
				sample.ElapsedMs = time.Since(started).Milliseconds()
				emit()
			case "reasoning":
				continue
			case "error":
				msg := ev.Item.Message
				if msg == "" {
					msg = "Codex CLI item failed."
				}
				advisory := ""
				if reMetadataFallback.MatchString(msg) {
					advisory = msg
				} else if m := reIgnoredSettings.FindStringSubmatch(msg); len(m) > 1 {
					advisory = m[1]
				}
				if !turnStarted && !turnCompleted && advisory != "" {
					cleaned := report.CleanText(advisory)
					if _, exists := warningSeen[cleaned]; !exists {
						warningSeen[cleaned] = struct{}{}
						warnings = append(warnings, cleaned)
					}
				} else {
					errs = append(errs, report.CleanText(msg))
				}
			default:
				itemType := ev.Item.Type
				if itemType == "" {
					itemType = "missing"
				}
				errs = append(errs, fmt.Sprintf("Unexpected Codex CLI item type: %s.", itemType))
			}
		}
	}
	if scanErr := scanner.Err(); scanErr != nil {
		errs = append(errs, fmt.Sprintf("Failed reading codex exec stdout: %v", scanErr))
	}

	<-stderrDone
	waitErr := cmd.Wait()
	timedOut := ctx.Err() == nil && opts.Timeout > 0 && errors.Is(runCtx.Err(), context.DeadlineExceeded)

	if len(warnings) > 0 {
		sample.TransportWarning = strings.Join(warnings, " ")
	}

	numbers := lmfpd.ParseNumbers(finalText)
	sample.RawText = finalText
	sample.Text = finalText
	sample.Count = len(numbers)

	if ctx.Err() != nil {
		sample.State = "cancelled"
		sample.Error = "Cancelled."
		return finish()
	}
	if timedOut {
		sample.State = "failed"
		sample.Error = fmt.Sprintf("Timed out after %.0fs waiting for codex exec.", opts.Timeout.Seconds())
		return finish()
	}

	stderrText := report.CleanText(stderrBuf.String())
	if waitErr != nil {
		if m := reConfigError.FindStringSubmatch(stderrText); m != nil {
			file, line, col, detail := m[1], m[2], m[3], m[4]
			sample.State = "failed"
			sample.Error = report.RedactSecrets(report.CleanText(fmt.Sprintf("Codex config: %s (%s:%s:%s)", detail, file, line, col)))
			return finish()
		}
	}

	if len(errs) == 0 && (waitErr != nil || !turnCompleted || finalText == "") {
		if stderrText != "" {
			errs = append(errs, stderrText)
		}
		if !turnCompleted {
			errs = append(errs, "Codex CLI did not complete its turn.")
		}
		if finalText == "" {
			errs = append(errs, "Codex CLI returned no final agent message.")
		}
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			errs = append(errs, fmt.Sprintf("codex exec exited with status %d.", exitErr.ExitCode()))
		} else {
			errs = append(errs, fmt.Sprintf("codex exec failed: %v.", waitErr))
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
