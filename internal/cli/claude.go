package cli

import (
	"errors"
	"strings"

	"github.com/spf13/cobra"

	"github.com/hunxuankai/modelfp/internal/adapter/claude"
)

func newClaudeCmd(app *App) *cobra.Command {
	var (
		settingsPaths []string
		bare          bool
		claudeBin     string
		detect        detectFlags
	)

	cmd := &cobra.Command{
		Use:   "claude",
		Short: "检测 Claude Code（默认配置或指定 settings JSON 文件）",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var cleaned []string
			if cmd.Flags().Changed("settings") {
				for _, raw := range settingsPaths {
					trimmed := strings.TrimSpace(raw)
					if trimmed == "" {
						return errors.New("请提供有效的 Claude settings JSON 文件路径")
					}
					cleaned = append(cleaned, trimmed)
				}
				if len(cleaned) == 0 {
					return errors.New("请提供有效的 Claude settings JSON 文件路径")
				}
			}

			targets, err := claude.BuildTargets(cleaned)
			if err != nil {
				return err
			}

			adp, ok := app.registry().Get("claude")
			if !ok {
				return errors.New("未注册 claude 适配器")
			}

			extra := make(map[string]string)
			if bare {
				extra["bare"] = "true"
			}
			if bin := strings.TrimSpace(claudeBin); bin != "" {
				extra["claude_bin"] = bin
			}
			if len(extra) == 0 {
				extra = nil
			}

			return runDetection(cmd.Context(), cmd, app, adp, targets, detect, extra)
		},
	}

	flags := cmd.Flags()
	flags.StringSliceVarP(&settingsPaths, "settings", "S", nil, "指定一个或多个 Claude settings JSON 文件（支持逗号分隔或重复传入）")
	flags.BoolVar(&bare, "bare", false, "透传 --bare（跳过 hooks/skills/MCP/CLAUDE.md；注意会跳过 OAuth/keychain 登录态）")
	flags.StringVar(&claudeBin, "claude-bin", "", "指定 claude 可执行文件路径")
	bindDetectFlags(flags, &detect)

	return cmd
}
