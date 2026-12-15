package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

type listTargetJSON struct {
	Tool    string `json:"tool"`
	Name    string `json:"name"`
	Profile string `json:"profile,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

type listToolJSON struct {
	Tool        string           `json:"tool"`
	DisplayName string           `json:"display_name"`
	Targets     []listTargetJSON `json:"targets"`
}

func newListCmd(app *App) *cobra.Command {
	var jsonOut bool

	cmd := &cobra.Command{
		Use:   "list",
		Short: "列出本机发现的所有 Codex 与 Claude Code 配置",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			adapters := app.registry().List()
			entries := make([]listToolJSON, 0, len(adapters))

			for _, adp := range adapters {
				targets, err := adp.Discover(ctx)
				if err != nil {
					return fmt.Errorf("发现 %s 配置失败: %w", adp.DisplayName(), err)
				}
				jsonTargets := make([]listTargetJSON, 0, len(targets))
				for _, t := range targets {
					jsonTargets = append(jsonTargets, listTargetJSON{
						Tool:    firstNonEmpty(t.Tool, adp.Name()),
						Name:    t.Name,
						Profile: t.Profile,
						Detail:  t.Detail,
					})
				}
				entries = append(entries, listToolJSON{
					Tool:        adp.Name(),
					DisplayName: adp.DisplayName(),
					Targets:     jsonTargets,
				})
			}

			if jsonOut {
				return writeIndentedJSON(cmd.OutOrStdout(), entries)
			}

			out := cmd.OutOrStdout()
			for i, entry := range entries {
				if i > 0 {
					fmt.Fprintln(out)
				}
				if len(entry.Targets) == 0 {
					fmt.Fprintf(out, "%s (0 个配置): 无\n", entry.DisplayName)
					continue
				}
				fmt.Fprintf(out, "%s (%d 个配置):\n", entry.DisplayName, len(entry.Targets))
				for _, t := range entry.Targets {
					if t.Detail != "" {
						fmt.Fprintf(out, "  - %s (%s)\n", t.Name, t.Detail)
					} else {
						fmt.Fprintf(out, "  - %s\n", t.Name)
					}
				}
			}
			return nil
		},
	}

	cmd.Flags().BoolVar(&jsonOut, "json", false, "以 JSON 格式输出发现的配置列表")
	return cmd
}
