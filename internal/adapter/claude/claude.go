package claude

import (
	"context"
	"fmt"
	"sort"
	"strings"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"

	"github.com/hunxuankai/modelfp/internal/adapter"
)

var _ adapter.Adapter = (*Adapter)(nil)

// Adapter implements adapter.Adapter for Claude Code.
type Adapter struct {
	Binary     string
	transports map[string]adapter.Transport
}

// New creates a Claude Code adapter registered with the L1 CLI transport.
func New(binary string) *Adapter {
	return &Adapter{
		Binary: binary,
		transports: map[string]adapter.Transport{
			"cli": &CLITransport{Binary: binary},
		},
	}
}

func (a *Adapter) Name() string {
	return "claude"
}

func (a *Adapter) DisplayName() string {
	return "Claude Code"
}

func (a *Adapter) Discover(ctx context.Context) ([]adapter.Target, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return BuildTargets(nil)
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
		if tr, ok := a.transports[key]; ok && tr != nil {
			return tr, nil
		}
	}
	return nil, fmt.Errorf("Unknown Claude transport %q. Supported transports: %s.", name, strings.Join(a.Transports(), ", "))
}

func (a *Adapter) effectiveBinary(opts adapter.SampleOptions) string {
	if opts.Extra != nil {
		if override := strings.TrimSpace(opts.Extra["claude_bin"]); override != "" {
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
			if _, err := ValidateSettingsFile(target.Profile); err != nil {
				return err
			}
		}
	}
	return nil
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

	if cliTr, ok := tr.(*CLITransport); ok {
		if cliTr == nil {
			failed := adapter.SampleProgress{
				State:         "failed",
				ExpectedCount: challenge.ExpectedCount,
				Transport:     "cli",
				Error:         "Claude CLI transport is nil.",
			}
			if onUpdate != nil {
				onUpdate(failed)
			}
			return failed
		}
		bin := a.effectiveBinary(opts)
		if bin == "" {
			bin = cliTr.Binary
		}
		resolved, resolveErr := ResolveExecutable(bin)
		if resolveErr != nil {
			failed := adapter.SampleProgress{
				State:         "failed",
				ExpectedCount: challenge.ExpectedCount,
				Transport:     cliTr.Name(),
				Error:         resolveErr.Error(),
			}
			if onUpdate != nil {
				onUpdate(failed)
			}
			return failed
		}
		cloned := *cliTr
		cloned.Binary = resolved
		tr = &cloned
	}

	return tr.RunSample(ctx, target, challenge, opts, onUpdate)
}
