package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/hunxuankai/modelfp/internal/adapter"
	"github.com/hunxuankai/modelfp/internal/adapter/claude"
	"github.com/hunxuankai/modelfp/internal/adapter/codex"
	"github.com/hunxuankai/modelfp/internal/data"
	"github.com/hunxuankai/modelfp/internal/engine"
	"github.com/hunxuankai/modelfp/internal/report"
	"github.com/hunxuankai/modelfp/internal/ui"
	"github.com/hunxuankai/modelfp/internal/updater"
	"github.com/hunxuankai/modelfp/internal/version"
)

const defaultRefreshWait = 5 * time.Second

// ExitError signals a specific process exit code with an optional error message.
// When Message is empty, the command has already rendered user-facing output.
type ExitError struct {
	Code    int
	Message string
}

func (e *ExitError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("exit status %d", e.Code)
}

// App holds injectable runtime dependencies for the CLI commands.
type App struct {
	Registry    *adapter.Registry
	DataManager func(dataDir string) *data.Manager
	ScorerLoad  func(ctx context.Context, dataDir string) (engine.Scorer, func(), error)
	UpdaterOpts func() updater.Options
	IsTTY       func() bool
}

// NewApp constructs the default production App wiring Codex and Claude adapters,
// fingerprint bank loading with background refresh wait, updater options, and TTY detection.
func NewApp() *App {
	reg := adapter.NewRegistry()
	_ = reg.Register(codex.New(""))
	_ = reg.Register(claude.New(""))

	app := &App{
		Registry: reg,
		DataManager: func(dataDir string) *data.Manager {
			return data.NewManager(dataDir)
		},
		UpdaterOpts: func() updater.Options {
			return updater.Options{
				CurrentVersion: version.Version,
			}
		},
		IsTTY: func() bool {
			return ui.IsInteractive(os.Stdout)
		},
	}

	app.ScorerLoad = func(ctx context.Context, dataDir string) (engine.Scorer, func(), error) {
		mgr := app.dataManager(dataDir)
		det, err := mgr.Load(ctx)
		if err != nil {
			return nil, nil, err
		}
		return det, func() { mgr.WaitRefresh(defaultRefreshWait) }, nil
	}

	return app
}

func (a *App) registry() *adapter.Registry {
	if a != nil && a.Registry != nil {
		return a.Registry
	}
	reg := adapter.NewRegistry()
	_ = reg.Register(codex.New(""))
	_ = reg.Register(claude.New(""))
	return reg
}

func (a *App) dataManager(dataDir string) *data.Manager {
	if a != nil && a.DataManager != nil {
		return a.DataManager(dataDir)
	}
	return data.NewManager(dataDir)
}

func (a *App) loadScorer(ctx context.Context, dataDir string) (engine.Scorer, func(), error) {
	if a != nil && a.ScorerLoad != nil {
		scorer, cleanup, err := a.ScorerLoad(ctx, dataDir)
		if err != nil {
			return nil, nil, err
		}
		if cleanup == nil {
			cleanup = func() {}
		}
		return scorer, cleanup, nil
	}
	mgr := a.dataManager(dataDir)
	det, err := mgr.Load(ctx)
	if err != nil {
		return nil, nil, err
	}
	return det, func() { mgr.WaitRefresh(defaultRefreshWait) }, nil
}

func (a *App) updaterOpts() updater.Options {
	if a != nil && a.UpdaterOpts != nil {
		return a.UpdaterOpts()
	}
	return updater.Options{
		CurrentVersion: version.Version,
	}
}

func (a *App) isTTY() bool {
	if a != nil && a.IsTTY != nil {
		return a.IsTTY()
	}
	return ui.IsInteractive(os.Stdout)
}

type detectFlags struct {
	model     string
	effort    string
	count     int
	parallel  int
	timeout   time.Duration
	strict    bool
	transport string
	jsonOut   bool
	output    string
	dataDir   string
	verbose   bool
}

func bindDetectFlags(fs *pflag.FlagSet, f *detectFlags) {
	fs.StringVarP(&f.model, "model", "m", "", "覆盖请求的模型名")
	fs.StringVarP(&f.effort, "effort", "e", "", "覆盖推理强度档位")
	fs.IntVarP(&f.count, "count", "c", 3, "每个目标采样的挑战题数（1-3）")
	fs.IntVarP(&f.parallel, "parallel", "p", 3, "单个目标内的最大并发采样数（1-3）")
	fs.DurationVar(&f.timeout, "timeout", 120*time.Second, "单题超时时间（0 表示不限制）")
	fs.BoolVar(&f.strict, "strict", false, "严格模式：必须完成 3 题且不做截断宽松评分")
	fs.StringVar(&f.transport, "transport", "auto", "驱动层选择（auto / cli / app-server）")
	fs.BoolVar(&f.jsonOut, "json", false, "向 stdout 输出完整结构化 JSON 报告")
	fs.StringVarP(&f.output, "output", "o", "", "将完整 JSON 报告写入指定文件路径")
	fs.StringVar(&f.dataDir, "data-dir", "", "使用本地指纹库目录（离线模式）")
	fs.BoolVar(&f.verbose, "verbose", false, "非交互输出时打印完整错误详情")
}

// NewRootCmd builds the Cobra root command and registers all subcommands and root shortcuts.
func NewRootCmd(app *App) *cobra.Command {
	if app == nil {
		app = NewApp()
	}

	var (
		codexProfiles   bool
		codexProfile    string
		codexProfileAll bool
		codexBin        string
		detect          detectFlags
	)

	rootCmd := &cobra.Command{
		Use:           "modelfp",
		Short:         "模型指纹检测工具（Model Fingerprint CLI）",
		Long:          "modelfp（模型指纹检测工具）— 面向本地 AI CLI 工具（Codex / Claude Code）的模型指纹检测 CLI。",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			profileChanged := cmd.Flags().Changed("codex-profile")
			if codexProfiles || codexProfileAll || profileChanged {
				return runCodex(cmd, app, codexOptions{
					list:           codexProfiles,
					profile:        codexProfile,
					profileChanged: profileChanged,
					all:            codexProfileAll,
					codexBin:       codexBin,
					detect:         detect,
				})
			}
			return cmd.Help()
		},
	}

	flags := rootCmd.Flags()
	flags.BoolVarP(&codexProfiles, "codex-profiles", "L", false, "列出本机所有 Codex Profile（等同于 modelfp codex -L）")
	flags.StringVarP(&codexProfile, "codex-profile", "P", "", "检测指定 Codex Profile，支持逗号分隔多个（等同于 modelfp codex -P）")
	flags.BoolVarP(&codexProfileAll, "codex-profile-all", "A", false, "检测全部本地 Codex Profile（等同于 modelfp codex -A）")
	flags.StringVar(&codexBin, "codex-bin", "", "指定 codex 可执行文件路径")
	bindDetectFlags(flags, &detect)

	rootCmd.AddCommand(
		newCodexCmd(app),
		newClaudeCmd(app),
		newListCmd(app),
		newAnalyzeCmd(app),
		newUpdateCmd(app),
		newVersionCmd(app),
	)

	return rootCmd
}

func runDetection(
	ctx context.Context,
	cmd *cobra.Command,
	app *App,
	adp adapter.Adapter,
	targets []adapter.Target,
	flags detectFlags,
	extra map[string]string,
) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if flags.timeout < 0 {
		return errors.New("--timeout 不能为负数")
	}
	if cmd.Flags().Changed("count") && flags.count < 1 {
		return fmt.Errorf("invalid count %d: must be between 1 and 3", flags.count)
	}
	if cmd.Flags().Changed("parallel") && flags.parallel < 1 {
		return fmt.Errorf("invalid parallel %d: must be between 1 and 3", flags.parallel)
	}

	runCfg := engine.RunConfig{
		Count:    flags.count,
		Parallel: flags.parallel,
		Options: adapter.SampleOptions{
			Model:     strings.TrimSpace(flags.model),
			Effort:    strings.TrimSpace(flags.effort),
			Strict:    flags.strict,
			Timeout:   flags.timeout,
			Transport: strings.TrimSpace(flags.transport),
			Extra:     extra,
		},
	}

	// Validate config and adapter targets BEFORE loading fingerprint data or launching TUI.
	validatedCfg, err := engine.ValidateRunConfig(runCfg)
	if err != nil {
		return err
	}
	if err := adp.Validate(ctx, targets, validatedCfg.Options); err != nil {
		return err
	}

	scorer, waitRefresh, err := app.loadScorer(ctx, flags.dataDir)
	if err != nil {
		return fmt.Errorf("加载指纹库失败: %w", err)
	}
	defer waitRefresh()

	runner := engine.NewRunner(scorer)
	interactive := !flags.jsonOut && app.isTTY() && cmd.OutOrStdout() == os.Stdout

	var (
		rep          *report.RunReport
		runErr       error
		runCancelled bool
	)
	if interactive {
		rep, runErr = ui.RunInteractive(ctx, func(runCtx context.Context, onEvent func(engine.Event)) (*report.RunReport, error) {
			r, err := runner.Run(runCtx, adp, targets, validatedCfg, onEvent)
			runCancelled = runCtx.Err() != nil
			return r, err
		}, adp.DisplayName(), scorer.BuiltAt())
	} else {
		rep, runErr = runner.Run(ctx, adp, targets, validatedCfg, nil)
	}

	if runErr != nil && rep == nil {
		return runErr
	}

	if flags.output != "" && rep != nil {
		if saveErr := report.Save(flags.output, rep); saveErr != nil {
			return fmt.Errorf("保存报告失败: %w", saveErr)
		}
	}

	if rep != nil {
		if flags.jsonOut {
			if err := writeIndentedJSON(cmd.OutOrStdout(), rep); err != nil {
				return err
			}
		} else if !interactive {
			ui.RenderPlainReport(cmd.OutOrStdout(), rep, flags.verbose)
		}
	}

	if runErr != nil {
		if interactive {
			return &ExitError{Code: 1}
		}
		return runErr
	}

	if ctx.Err() != nil || runCancelled || hasAnyCancelledSample(rep) || (!hasAnyScored(rep) && hasAnyTargetError(rep)) {
		return &ExitError{Code: 1}
	}
	return nil
}

func hasAnyScored(rep *report.RunReport) bool {
	if rep == nil {
		return false
	}
	for _, t := range rep.Targets {
		if t.Analysis != nil {
			return true
		}
	}
	return false
}

func hasAnyCancelledSample(rep *report.RunReport) bool {
	if rep == nil {
		return false
	}
	for _, t := range rep.Targets {
		for _, s := range t.Samples {
			if strings.EqualFold(strings.TrimSpace(s.State), "cancelled") {
				return true
			}
		}
	}
	return false
}

func hasAnyTargetError(rep *report.RunReport) bool {
	if rep == nil {
		return false
	}
	for _, t := range rep.Targets {
		if t.Error != "" || len(t.ErrorGroups) > 0 {
			return true
		}
	}
	return false
}

func writeIndentedJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func parseCommaList(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
