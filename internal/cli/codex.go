package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hunxuankai/modelfp/internal/adapter/codex"
)

type codexOptions struct {
	list           bool
	profile        string
	profileChanged bool
	all            bool
	codexBin       string
	detect         detectFlags
}

func newCodexCmd(app *App) *cobra.Command {
	var opts codexOptions

	cmd := &cobra.Command{
		Use:   "codex",
		Short: "检测 Codex（默认配置、指定 Profile 或全部 Profile）",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.profileChanged = cmd.Flags().Changed("profile")
			return runCodex(cmd, app, opts)
		},
	}

	flags := cmd.Flags()
	flags.BoolVarP(&opts.list, "list", "L", false, "列出本机所有 Codex Profile")
	flags.StringVarP(&opts.profile, "profile", "P", "", "检测指定 Codex Profile，支持逗号分隔多个（例如 -P a,b）")
	flags.BoolVarP(&opts.all, "all", "A", false, "检测全部本地 Codex Profile")
	flags.StringVar(&opts.codexBin, "codex-bin", "", "指定 codex 可执行文件路径")
	bindDetectFlags(flags, &opts.detect)

	return cmd
}

func runCodex(cmd *cobra.Command, app *App, opts codexOptions) error {
	hasProfile := opts.profileChanged || strings.TrimSpace(opts.profile) != ""

	if opts.list && (hasProfile || opts.all) {
		return errors.New("参数冲突：-L/--list 不能与 -P/--profile 或 -A/--all 同时使用")
	}
	if hasProfile && opts.all {
		return errors.New("参数冲突：-P/--profile 不能与 -A/--all 同时使用")
	}

	if opts.list {
		profiles, err := codex.DiscoverProfiles()
		if err != nil {
			return fmt.Errorf("发现 Codex Profile 失败: %w", err)
		}
		if opts.detect.jsonOut {
			if profiles == nil {
				profiles = []string{}
			}
			return writeIndentedJSON(cmd.OutOrStdout(), profiles)
		}
		if len(profiles) == 0 {
			fmt.Fprintf(cmd.OutOrStdout(), "未在 %s 中找到任何 Codex Profile（*.config.toml）。\n", codex.CodexHome())
			return nil
		}
		for _, p := range profiles {
			fmt.Fprintln(cmd.OutOrStdout(), p)
		}
		return nil
	}

	var selection []string
	if hasProfile {
		selection = parseCommaList(opts.profile)
		if len(selection) == 0 {
			return errors.New("请提供至少一个非空的 Codex Profile 名称，运行 modelfp codex -L 查看本地配置")
		}
	}

	selected, err := codex.SelectProfiles(selection, opts.all)
	if err != nil {
		return err
	}
	targets := codex.BuildTargets(selected)

	adp, ok := app.registry().Get("codex")
	if !ok {
		return errors.New("未注册 codex 适配器")
	}

	var extra map[string]string
	if bin := strings.TrimSpace(opts.codexBin); bin != "" {
		extra = map[string]string{"codex_bin": bin}
	}

	return runDetection(cmd.Context(), cmd, app, adp, targets, opts.detect, extra)
}
