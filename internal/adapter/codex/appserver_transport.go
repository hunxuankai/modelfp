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
	"strconv"
	"strings"
	"sync"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/hunxuankai/modelfp/internal/adapter"
	"github.com/hunxuankai/modelfp/internal/report"
)

const (
	defaultCodexClientVersion = "0.177.1"
	appServerShutdownGrace    = 200 * time.Millisecond
)

var (
	reSemver          = regexp.MustCompile(`\d+\.\d+\.\d+`)
	codexVersionCache sync.Map // map[string]string
)

var _ adapter.Transport = (*AppServerTransport)(nil)

// AppServerTransport executes fingerprint challenges via the official
// `codex app-server --stdio` JSON-RPC protocol.
type AppServerTransport struct {
	Binary        string
	ExtraArgs     []string
	ClientVersion string
}

func (t *AppServerTransport) Name() string {
	return "app-server"
}

func detectCodexVersion(ctx context.Context, exe string) string {
	if cached, ok := codexVersionCache.Load(exe); ok {
		if ver, ok := cached.(string); ok && ver != "" {
			return ver
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	verCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	out, err := exec.CommandContext(verCtx, exe, "--version").CombinedOutput()
	if err == nil {
		if match := reSemver.FindString(string(out)); match != "" {
			codexVersionCache.Store(exe, match)
			return match
		}
	}
	if ctx.Err() == nil {
		codexVersionCache.Store(exe, defaultCodexClientVersion)
	}
	return defaultCodexClientVersion
}

func buildEnvWithCodexHome(codexHome string) []string {
	env := os.Environ()
	if codexHome == "" {
		return env
	}
	targetVal := "CODEX_HOME=" + codexHome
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

type rpcEnvelope struct {
	ID     *json.RawMessage `json:"id,omitempty"`
	Method string           `json:"method,omitempty"`
	Params json.RawMessage  `json:"params,omitempty"`
	Result json.RawMessage  `json:"result,omitempty"`
	Error  *rpcError        `json:"error,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type appServerErrorDetail struct {
	Message           string `json:"message"`
	AdditionalDetails string `json:"additionalDetails"`
}

func parseRPCID(raw *json.RawMessage) (int, bool) {
	if raw == nil {
		return 0, false
	}
	trimmed := strings.TrimSpace(string(*raw))
	if trimmed == "" || trimmed == "null" {
		return 0, false
	}
	var n int
	if err := json.Unmarshal([]byte(trimmed), &n); err == nil {
		return n, true
	}
	var s string
	if err := json.Unmarshal([]byte(trimmed), &s); err == nil {
		if parsed, err := strconv.Atoi(s); err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func formatAppServerError(msg, details string) string {
	cleanMsg := report.CleanText(msg)
	cleanDetails := report.CleanText(details)
	switch {
	case cleanMsg == "" && cleanDetails == "":
		return ""
	case cleanMsg == "":
		return cleanDetails
	case cleanDetails == "":
		return cleanMsg
	case strings.Contains(cleanMsg, cleanDetails):
		return cleanMsg
	case strings.Contains(cleanDetails, cleanMsg):
		return cleanDetails
	default:
		return cleanMsg + ": " + cleanDetails
	}
}

func sanitizeAppServerWarning(msg string) string {
	if m := reIgnoredSettings.FindStringSubmatch(msg); len(m) > 1 {
		msg = m[1]
	}
	return report.RedactSecrets(report.CleanText(msg))
}

func (t *AppServerTransport) RunSample(
	ctx context.Context,
	target adapter.Target,
	challenge lmfpd.Challenge,
	opts adapter.SampleOptions,
	onUpdate func(adapter.SampleProgress),
) adapter.SampleProgress {
	if ctx == nil {
		ctx = context.Background()
	}

	var binary, clientVersion string
	var extraArgs []string
	if t != nil {
		binary = t.Binary
		extraArgs = t.ExtraArgs
		clientVersion = t.ClientVersion
	}

	started := time.Now()
	sample := adapter.SampleProgress{
		State:         "waiting",
		ExpectedCount: challenge.ExpectedCount,
		Transport:     "app-server",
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

	bin := binary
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

	workDir, err := os.MkdirTemp("", "modelfp-codex-work-*")
	if err != nil {
		sample.State = "failed"
		sample.Error = report.RedactSecrets(report.CleanText(fmt.Sprintf("Failed to create temp directory: %v", err)))
		return finish()
	}
	defer os.RemoveAll(workDir)

	layeredHome, homeCleanup, err := PrepareLayeredCodexHome(CodexHome(), target.Profile)
	if err != nil {
		sample.State = "failed"
		sample.Error = report.RedactSecrets(report.CleanText(err.Error()))
		return finish()
	}
	defer homeCleanup()

	version := strings.TrimSpace(clientVersion)
	if version == "" {
		if len(extraArgs) > 0 {
			version = defaultCodexClientVersion
		} else {
			version = detectCodexVersion(ctx, exe)
		}
	}

	if ctx.Err() != nil {
		sample.State = "cancelled"
		sample.Error = "Cancelled."
		return finish()
	}

	args := make([]string, 0, len(extraArgs)+10)
	args = append(args, extraArgs...)
	args = append(args,
		"app-server",
		"--stdio",
		"--disable", "shell_tool",
		"-c", "tools.web_search=false",
	)
	if opts.Effort != "" {
		args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", opts.Effort))
	}

	timeoutCtx := ctx
	var cancelTimeout context.CancelFunc
	if opts.Timeout > 0 {
		timeoutCtx, cancelTimeout = context.WithTimeout(ctx, opts.Timeout)
		defer cancelTimeout()
	}
	procCtx, cancelProc := context.WithCancel(timeoutCtx)
	defer cancelProc()

	cmd := exec.CommandContext(procCtx, exe, args...)
	cmd.Dir = workDir
	cmd.Env = buildEnvWithCodexHome(layeredHome)
	cmd.WaitDelay = 2 * time.Second

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		sample.State = "failed"
		sample.Error = report.RedactSecrets(report.CleanText(fmt.Sprintf("Failed to open codex app-server stdin: %v", err)))
		return finish()
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		sample.State = "failed"
		sample.Error = report.RedactSecrets(report.CleanText(fmt.Sprintf("Failed to open codex app-server stdout: %v", err)))
		return finish()
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		sample.State = "failed"
		sample.Error = report.RedactSecrets(report.CleanText(fmt.Sprintf("Failed to open codex app-server stderr: %v", err)))
		return finish()
	}

	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			sample.State = "cancelled"
			sample.Error = "Cancelled."
			return finish()
		}
		sample.State = "failed"
		sample.Error = report.RedactSecrets(report.CleanText(fmt.Sprintf("Failed to start codex app-server: %v", err)))
		return finish()
	}

	var stderrBuf bytes.Buffer
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		_, _ = io.Copy(&stderrBuf, stderrPipe)
	}()

	var closeStdinOnce sync.Once
	closeStdin := func() {
		closeStdinOnce.Do(func() {
			_ = stdinPipe.Close()
		})
	}

	writeRPC := func(payload any) error {
		b, marshalErr := json.Marshal(payload)
		if marshalErr != nil {
			return marshalErr
		}
		b = append(b, '\n')
		_, writeErr := stdinPipe.Write(b)
		return writeErr
	}

	var (
		streamedBuf   strings.Builder
		finalText     string
		turnCompleted bool
		turnFailed    bool
		localShutdown bool
		writeFailed   string
		errs          []string
		retryErrs     []string
		warnings      []string
		warningSeen   = make(map[string]struct{})
	)

	initReq := map[string]any{
		"id":     1,
		"method": "initialize",
		"params": map[string]any{
			"clientInfo": map[string]any{
				"name":    "codex-tui",
				"version": version,
			},
			"capabilities": map[string]any{
				"experimentalApi": true,
			},
		},
	}

	var scanErr error
	if err := writeRPC(initReq); err != nil {
		writeFailed = fmt.Sprintf("Failed to send initialize request to codex app-server: %v", err)
	} else {
		scanner := bufio.NewScanner(stdoutPipe)
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
		lineNum := 0

	scanLoop:
		for scanner.Scan() {
			lineNum++
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}

			var ev rpcEnvelope
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				errs = append(errs, fmt.Sprintf("Invalid JSON on stdout line %d.", lineNum))
				continue
			}

			if ev.Method != "" {
				switch ev.Method {
				case "warning":
					var p struct {
						Message string `json:"message"`
					}
					if err := json.Unmarshal(ev.Params, &p); err == nil {
						cleaned := sanitizeAppServerWarning(p.Message)
						if cleaned != "" {
							if _, exists := warningSeen[cleaned]; !exists {
								warningSeen[cleaned] = struct{}{}
								warnings = append(warnings, cleaned)
							}
						}
					}

				case "item/agentMessage/delta":
					var p struct {
						Delta string `json:"delta"`
					}
					if err := json.Unmarshal(ev.Params, &p); err == nil && p.Delta != "" {
						streamedBuf.WriteString(p.Delta)
						streamed := streamedBuf.String()
						if sample.FirstByteMs == nil {
							ms := time.Since(started).Milliseconds()
							sample.FirstByteMs = &ms
						}
						sample.RawText = streamed
						sample.Text = streamed
						sample.Count = len(lmfpd.ParseNumbers(streamed))
						sample.State = "streaming"
						sample.ElapsedMs = time.Since(started).Milliseconds()
						emit()
					}

				case "item/completed":
					var p struct {
						Item *struct {
							Type string `json:"type"`
							Text string `json:"text"`
						} `json:"item"`
					}
					if err := json.Unmarshal(ev.Params, &p); err == nil && p.Item != nil {
						switch p.Item.Type {
						case "agentMessage":
							if p.Item.Text != "" {
								finalText = p.Item.Text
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
							}
						case "userMessage", "reasoning":
							// Expected non-tool conversation items; ignore.
						default:
							errs = append(errs, fmt.Sprintf("Model invoked tool (%s); fingerprint requires direct text generation.", p.Item.Type))
						}
					}

				case "error":
					var p struct {
						WillRetry bool                  `json:"willRetry"`
						Error     *appServerErrorDetail `json:"error"`
						Message   string                `json:"message"`
					}
					if err := json.Unmarshal(ev.Params, &p); err == nil {
						var msg string
						if p.Error != nil {
							msg = formatAppServerError(p.Error.Message, p.Error.AdditionalDetails)
						} else {
							msg = report.CleanText(p.Message)
						}
						if msg == "" {
							msg = "Codex app-server reported an error."
						}
						if p.WillRetry {
							retryErrs = append(retryErrs, msg)
						} else {
							errs = append(errs, msg)
						}
					}

				case "turn/completed":
					var p struct {
						Turn *struct {
							Status string                `json:"status"`
							Error  *appServerErrorDetail `json:"error"`
							Items  []struct {
								Type string `json:"type"`
								Text string `json:"text"`
							} `json:"items"`
						} `json:"turn"`
					}
					if err := json.Unmarshal(ev.Params, &p); err == nil && p.Turn != nil {
						if finalText == "" {
							for _, item := range p.Turn.Items {
								if item.Type == "agentMessage" && item.Text != "" {
									finalText = item.Text
									if sample.FirstByteMs == nil {
										ms := time.Since(started).Milliseconds()
										sample.FirstByteMs = &ms
									}
								}
							}
						}
						if p.Turn.Error != nil {
							if turnErr := formatAppServerError(p.Turn.Error.Message, p.Turn.Error.AdditionalDetails); turnErr != "" {
								errs = append([]string{turnErr}, errs...)
							}
						}
						if p.Turn.Status != "" && p.Turn.Status != "completed" {
							turnFailed = true
							if len(errs) == 0 && len(retryErrs) == 0 {
								errs = append(errs, fmt.Sprintf("Codex app-server turn %s.", p.Turn.Status))
							}
						}
					}
					turnCompleted = true
					localShutdown = true
					break scanLoop
				}
				continue
			}

			id, ok := parseRPCID(ev.ID)
			if !ok {
				continue
			}
			if ev.Error != nil {
				msg := report.CleanText(ev.Error.Message)
				if msg == "" {
					msg = fmt.Sprintf("Codex app-server RPC error (code %d).", ev.Error.Code)
				}
				errs = append(errs, msg)
				localShutdown = true
				break scanLoop
			}

			switch id {
			case 1:
				if err := writeRPC(map[string]any{
					"method": "initialized",
					"params": map[string]any{},
				}); err != nil {
					writeFailed = fmt.Sprintf("Failed to send initialized notification: %v", err)
					break
				}
				threadParams := map[string]any{
					"cwd":            workDir,
					"sandbox":        "read-only",
					"approvalPolicy": "never",
					"ephemeral":      true,
					"threadSource":   "user",
				}
				if opts.Model != "" {
					threadParams["model"] = opts.Model
				}
				if err := writeRPC(map[string]any{
					"id":     2,
					"method": "thread/start",
					"params": threadParams,
				}); err != nil {
					writeFailed = fmt.Sprintf("Failed to send thread/start request: %v", err)
					break
				}

			case 2:
				var res struct {
					Thread struct {
						ID string `json:"id"`
					} `json:"thread"`
				}
				if err := json.Unmarshal(ev.Result, &res); err != nil || strings.TrimSpace(res.Thread.ID) == "" {
					errs = append(errs, "Codex app-server thread/start returned no thread ID.")
					localShutdown = true
					break
				}
				threadID := strings.TrimSpace(res.Thread.ID)
				sample.TransportSessionID = threadID
				if err := writeRPC(map[string]any{
					"id":     3,
					"method": "turn/start",
					"params": map[string]any{
						"threadId": threadID,
						"input": []map[string]any{
							{
								"type": "text",
								"text": challenge.Prompt,
							},
						},
					},
				}); err != nil {
					writeFailed = fmt.Sprintf("Failed to send turn/start request: %v", err)
					break
				}

			case 3:
				// turn/start acknowledged; await streaming notifications and turn/completed.
			}

			if localShutdown || writeFailed != "" {
				break
			}
		}
		scanErr = scanner.Err()
	}

	closeStdin()

	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		_, _ = io.Copy(io.Discard, stdoutPipe)
	}()

	if localShutdown {
		allPipesClosed := make(chan struct{})
		go func() {
			<-drainDone
			<-stderrDone
			close(allPipesClosed)
		}()
		timer := time.NewTimer(appServerShutdownGrace)
		select {
		case <-allPipesClosed:
			timer.Stop()
		case <-timer.C:
			cancelProc()
			<-allPipesClosed
		}
	} else {
		<-drainDone
		<-stderrDone
	}

	waitErr := cmd.Wait()
	timedOut := !localShutdown && ctx.Err() == nil && opts.Timeout > 0 && errors.Is(timeoutCtx.Err(), context.DeadlineExceeded)

	if scanErr != nil && !localShutdown && ctx.Err() == nil && !timedOut {
		errs = append(errs, fmt.Sprintf("Failed reading codex app-server stdout: %v", scanErr))
	}

	if len(warnings) > 0 {
		sample.TransportWarning = strings.Join(warnings, " ")
	}

	if finalText == "" && streamedBuf.Len() > 0 {
		finalText = streamedBuf.String()
	}
	numbers := lmfpd.ParseNumbers(finalText)
	sample.RawText = finalText
	sample.Text = finalText
	sample.Count = len(numbers)

	if ctx.Err() != nil && !turnCompleted {
		sample.State = "cancelled"
		sample.Error = "Cancelled."
		return finish()
	}
	if timedOut {
		sample.State = "failed"
		sample.Error = fmt.Sprintf("Timed out after %.0fs waiting for codex app-server.", opts.Timeout.Seconds())
		return finish()
	}

	stderrText := report.CleanText(stderrBuf.String())
	if !localShutdown && waitErr != nil {
		if m := reConfigError.FindStringSubmatch(stderrText); m != nil {
			file, line, col, detail := m[1], m[2], m[3], m[4]
			sample.State = "failed"
			sample.Error = report.RedactSecrets(report.CleanText(fmt.Sprintf("Codex config: %s (%s:%s:%s)", detail, file, line, col)))
			return finish()
		}
	}

	if len(errs) == 0 && len(retryErrs) > 0 && (!turnCompleted || turnFailed || finalText == "") {
		errs = append(errs, retryErrs[len(retryErrs)-1])
	}

	if len(errs) == 0 && ((!localShutdown && waitErr != nil) || !turnCompleted || turnFailed || finalText == "") {
		if writeFailed != "" {
			errs = append(errs, writeFailed)
		}
		if stderrText != "" {
			errs = append(errs, stderrText)
		}
		if !turnCompleted {
			errs = append(errs, "Codex app-server did not complete its turn.")
		}
		if finalText == "" {
			errs = append(errs, "Codex app-server returned no final agent message.")
		}
	}

	if !localShutdown && waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			errs = append(errs, fmt.Sprintf("codex app-server exited with status %d.", exitErr.ExitCode()))
		} else {
			errs = append(errs, fmt.Sprintf("codex app-server failed: %v.", waitErr))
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
