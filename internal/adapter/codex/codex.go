package codex

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/hunxuankai/modelfp/internal/adapter"
)

var (
	_         adapter.Adapter = (*Adapter)(nil)
	reHTTP403                 = regexp.MustCompile(`(?i)(?:\b403\b|\bforbidden\b)`)
)

// Adapter implements adapter.Adapter for the Codex CLI.
type Adapter struct {
	Binary     string
	transports map[string]adapter.Transport
}

// New creates a Codex adapter registered with the L1 CLI and L2 app-server transports.
func New(binary string) *Adapter {
	return &Adapter{
		Binary: binary,
		transports: map[string]adapter.Transport{
			"cli":        &CLITransport{Binary: binary},
			"app-server": &AppServerTransport{Binary: binary},
		},
	}
}

func (a *Adapter) Name() string {
	return "codex"
}

func (a *Adapter) DisplayName() string {
	return "Codex CLI"
}

func (a *Adapter) Discover(ctx context.Context) ([]adapter.Target, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	profiles, err := DiscoverProfiles()
	if err != nil {
		return nil, err
	}
	if len(profiles) == 0 {
		return nil, nil
	}
	return BuildTargets(profiles), nil
}

func (a *Adapter) Transports() []string {
	if a == nil || len(a.transports) == 0 {
		return nil
	}
	names := make([]string, 0, len(a.transports))
	for name := range a.transports {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (a *Adapter) resolveTransport(name string) (adapter.Transport, error) {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" || key == "auto" {
		key = "cli"
	}
	if a != nil && a.transports != nil {
		if tr, ok := a.transports[key]; ok {
			return tr, nil
		}
	}
	return nil, fmt.Errorf("Unknown Codex transport %q. Supported transports: %s.", name, strings.Join(a.Transports(), ", "))
}

func (a *Adapter) effectiveBinary(opts adapter.SampleOptions) string {
	if opts.Extra != nil {
		if override := strings.TrimSpace(opts.Extra["codex_bin"]); override != "" {
			return override
		}
	}
	if a != nil {
		return a.Binary
	}
	return ""
}

func (a *Adapter) Validate(ctx context.Context, targets []adapter.Target, opts adapter.SampleOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := a.resolveTransport(opts.Transport); err != nil {
		return err
	}
	if _, err := ResolveExecutable(a.effectiveBinary(opts)); err != nil {
		return err
	}
	for _, target := range targets {
		if target.Profile != "" {
			if err := checkProfile(target.Profile); err != nil {
				return err
			}
		}
	}
	return nil
}

func shouldFallbackToAppServer(errMsg string) bool {
	return reHTTP403.MatchString(errMsg)
}

func (a *Adapter) prepareTransport(tr adapter.Transport, opts adapter.SampleOptions) (adapter.Transport, error) {
	switch concrete := tr.(type) {
	case *CLITransport:
		bin := a.effectiveBinary(opts)
		if bin == "" {
			bin = concrete.Binary
		}
		resolved, err := ResolveExecutable(bin)
		if err != nil {
			return nil, err
		}
		cloned := *concrete
		cloned.Binary = resolved
		return &cloned, nil
	case *AppServerTransport:
		bin := a.effectiveBinary(opts)
		if bin == "" {
			bin = concrete.Binary
		}
		resolved, err := ResolveExecutable(bin)
		if err != nil {
			return nil, err
		}
		cloned := *concrete
		cloned.Binary = resolved
		return &cloned, nil
	default:
		return tr, nil
	}
}

func (a *Adapter) RunSample(
	ctx context.Context,
	target adapter.Target,
	challenge lmfpd.Challenge,
	opts adapter.SampleOptions,
	onUpdate func(adapter.SampleProgress),
) adapter.SampleProgress {
	if ctx.Err() != nil {
		cancelled := adapter.SampleProgress{
			State:         "cancelled",
			ExpectedCount: challenge.ExpectedCount,
			Error:         "Cancelled.",
		}
		if onUpdate != nil {
			onUpdate(cancelled)
		}
		return cancelled
	}

	mode := strings.ToLower(strings.TrimSpace(opts.Transport))
	if mode == "" || mode == "auto" {
		cliTr, err := a.resolveTransport("cli")
		if err != nil {
			failed := adapter.SampleProgress{
				State:         "failed",
				ExpectedCount: challenge.ExpectedCount,
				Error:         err.Error(),
			}
			if onUpdate != nil {
				onUpdate(failed)
			}
			return failed
		}
		preparedCLI, err := a.prepareTransport(cliTr, opts)
		if err != nil {
			failed := adapter.SampleProgress{
				State:         "failed",
				ExpectedCount: challenge.ExpectedCount,
				Transport:     cliTr.Name(),
				Error:         err.Error(),
			}
			if onUpdate != nil {
				onUpdate(failed)
			}
			return failed
		}

		var appServerTr adapter.Transport
		var hasAppServer bool
		if a != nil && a.transports != nil {
			appServerTr, hasAppServer = a.transports["app-server"]
		}

		cliOnUpdate := onUpdate
		if hasAppServer && onUpdate != nil {
			cliOnUpdate = func(p adapter.SampleProgress) {
				if p.State == "failed" && ctx.Err() == nil && shouldFallbackToAppServer(p.Error) {
					return
				}
				onUpdate(p)
			}
		}

		res := preparedCLI.RunSample(ctx, target, challenge, opts, cliOnUpdate)
		if res.State == "failed" && ctx.Err() == nil && hasAppServer && shouldFallbackToAppServer(res.Error) {
			preparedAppServer, prepErr := a.prepareTransport(appServerTr, opts)
			if prepErr != nil {
				failed := adapter.SampleProgress{
					State:         "failed",
					ExpectedCount: challenge.ExpectedCount,
					Transport:     appServerTr.Name(),
					Error:         prepErr.Error(),
				}
				if onUpdate != nil {
					onUpdate(failed)
				}
				return failed
			}
			return preparedAppServer.RunSample(ctx, target, challenge, opts, onUpdate)
		}
		return res
	}

	tr, err := a.resolveTransport(opts.Transport)
	if err != nil {
		failed := adapter.SampleProgress{
			State:         "failed",
			ExpectedCount: challenge.ExpectedCount,
			Error:         err.Error(),
		}
		if onUpdate != nil {
			onUpdate(failed)
		}
		return failed
	}

	prepared, err := a.prepareTransport(tr, opts)
	if err != nil {
		failed := adapter.SampleProgress{
			State:         "failed",
			ExpectedCount: challenge.ExpectedCount,
			Transport:     tr.Name(),
			Error:         err.Error(),
		}
		if onUpdate != nil {
			onUpdate(failed)
		}
		return failed
	}

	return prepared.RunSample(ctx, target, challenge, opts, onUpdate)
}
