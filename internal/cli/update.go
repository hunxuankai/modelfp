package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/hunxuankai/modelfp/internal/updater"
	"github.com/hunxuankai/modelfp/internal/version"
)

func newUpdateCmd(app *App) *cobra.Command {
	var (
		dataOnly  bool
		selfOnly  bool
		checkOnly bool
	)

	cmd := &cobra.Command{
		Use:   "update",
		Short: "更新指纹库与 modelfp 程序本体",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			out := cmd.OutOrStdout()

			updateData := dataOnly || (!dataOnly && !selfOnly)
			updateSelf := selfOnly || (!dataOnly && !selfOnly)

			if updateData {
				mgr := app.dataManager("")
				if checkOnly {
					res, err := mgr.CheckUpdate(ctx)
					if err != nil {
						return fmt.Errorf("检查指纹库更新失败: %w", err)
					}
					if res.Updated {
						oldBuiltAt := firstNonEmpty(res.OldBuiltAt, "未缓存")
						fmt.Fprintf(out, "指纹库有更新: %s -> %s\n", oldBuiltAt, res.NewBuiltAt)
					} else {
						fmt.Fprintf(out, "指纹库已是最新 (%s)\n", firstNonEmpty(res.NewBuiltAt, res.OldBuiltAt))
					}
				} else {
					res, err := mgr.ForceUpdate(ctx)
					if err != nil {
						return fmt.Errorf("更新指纹库失败: %w", err)
					}
					if res.Updated {
						oldBuiltAt := firstNonEmpty(res.OldBuiltAt, "未缓存")
						fmt.Fprintf(out, "指纹库已更新: %s -> %s\n", oldBuiltAt, res.NewBuiltAt)
					} else {
						fmt.Fprintf(out, "指纹库已是最新 (%s)\n", firstNonEmpty(res.NewBuiltAt, res.OldBuiltAt))
					}
				}
			}

			if updateSelf {
				opts := app.updaterOpts()
				if checkOnly {
					info, err := updater.CheckLatest(ctx, opts)
					switch {
					case errors.Is(err, updater.ErrNoReleases):
						fmt.Fprintln(out, "modelfp 暂未发布任何正式版本")
					case err != nil:
						return fmt.Errorf("检查程序更新失败: %w", err)
					case info.HasUpdate:
						fmt.Fprintf(out, "modelfp 有新版本可用: %s -> %s\n", firstNonEmpty(info.CurrentVersion, version.Version), info.LatestVersion)
					default:
						fmt.Fprintf(out, "modelfp 已是最新版本 (%s)\n", firstNonEmpty(info.CurrentVersion, version.Version))
					}
				} else {
					execPath, err := os.Executable()
					if err != nil {
						return fmt.Errorf("定位当前可执行文件失败: %w", err)
					}
					if resolved, resolveErr := filepath.EvalSymlinks(execPath); resolveErr == nil && resolved != "" {
						execPath = resolved
					}

					info, err := updater.ApplyUpdate(ctx, opts, execPath)
					switch {
					case errors.Is(err, updater.ErrNoReleases):
						fmt.Fprintln(out, "modelfp 暂未发布任何正式版本")
					case err != nil:
						return fmt.Errorf("更新程序失败: %w", err)
					case info.HasUpdate:
						fmt.Fprintf(out, "modelfp 已升级: %s -> %s\n", firstNonEmpty(info.CurrentVersion, version.Version), info.LatestVersion)
					default:
						fmt.Fprintf(out, "modelfp 已是最新版本 (%s)\n", firstNonEmpty(info.CurrentVersion, version.Version))
					}
				}
			}

			return nil
		},
	}

	flags := cmd.Flags()
	flags.BoolVar(&dataOnly, "data", false, "仅更新指纹库")
	flags.BoolVar(&selfOnly, "self", false, "仅更新 modelfp 程序本体")
	flags.BoolVar(&checkOnly, "check", false, "仅检查更新，不执行写入")

	return cmd
}
