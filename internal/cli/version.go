package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/hunxuankai/modelfp/internal/version"
)

func newVersionCmd(app *App) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "显示程序版本、Commit、编译日期与指纹库构建日期",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			out := cmd.OutOrStdout()
			fmt.Fprintln(out, version.Summary())

			builtAt := app.dataManager("").CachedBuiltAt()
			if builtAt == "" {
				builtAt = "未缓存"
			}
			fmt.Fprintf(out, "指纹库: %s\n", builtAt)
		},
	}
}
