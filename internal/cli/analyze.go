package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/hunxuankai/modelfp/internal/report"
	"github.com/hunxuankai/modelfp/internal/ui"
)

func newAnalyzeCmd(app *App) *cobra.Command {
	var (
		strict  bool
		jsonOut bool
		output  string
		dataDir string
		verbose bool
	)

	cmd := &cobra.Command{
		Use:   "analyze <report.json>",
		Short: "使用最新指纹库对历史报告 JSON 离线重新评分",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rep, err := report.Load(args[0])
			if err != nil {
				return err
			}

			scorer, waitRefresh, err := app.loadScorer(cmd.Context(), dataDir)
			if err != nil {
				return fmt.Errorf("加载指纹库失败: %w", err)
			}
			defer waitRefresh()

			reanalyzed, err := report.Reanalyze(rep, scorer, strict)
			if err != nil {
				return err
			}

			if output != "" {
				if err := report.Save(output, reanalyzed); err != nil {
					return fmt.Errorf("保存报告失败: %w", err)
				}
			}

			if jsonOut {
				return writeIndentedJSON(cmd.OutOrStdout(), reanalyzed)
			}

			ui.RenderPlainReport(cmd.OutOrStdout(), reanalyzed, verbose)
			return nil
		},
	}

	flags := cmd.Flags()
	flags.BoolVar(&strict, "strict", false, "严格模式：必须完成 3 题且不做截断宽松评分")
	flags.BoolVar(&jsonOut, "json", false, "向 stdout 输出重新评分后的 JSON 报告")
	flags.StringVarP(&output, "output", "o", "", "将重新评分后的 JSON 报告写入指定文件")
	flags.StringVar(&dataDir, "data-dir", "", "使用本地指纹库目录（离线模式）")
	flags.BoolVar(&verbose, "verbose", false, "打印完整错误详情")

	return cmd
}
