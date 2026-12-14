// Package acp — драйвер любого агента с Agent Client Protocol на stdio. Песочница и настройки у агента свои.
package acp

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	protocol "github.com/hakastein/smith/internal/acp"
	"github.com/hakastein/smith/internal/launch"
)

func init() {
	drivers.Register("acp", drivers.Factory{Gaps: Gaps,
		New: func(s drivers.Settings, setup drivers.Setup) (drivers.Driver, error) { return New(s, setup) }})
}

func Gaps(ctx context.Context, settings drivers.Settings, _ map[string]string) []drivers.Gap {
	if settings.Bin == "" {
		return []drivers.Gap{{ID: "driver-acp", Message: "драйверу acp не задана программа агента"}}
	}
	return launch.BinaryGap(ctx, "acp", settings)
}

type Driver struct {
	settings drivers.Settings
	env      []string
}

func New(settings drivers.Settings, setup drivers.Setup) (*Driver, error) {
	if settings.Bin == "" {
		return nil, errors.New("драйверу acp не задана программа агента")
	}
	cmp.Or(setup.Logger, slog.Default()).Info("драйвер готов", "driver", "acp", "bin", settings.Bin, "args", settings.Args)
	return &Driver{settings: settings, env: setup.Environ(settings, nil)}, nil
}

func (d *Driver) Run(ctx context.Context, a drivers.Args, t *agent.Telemetry) (*agent.Outcome, error) {
	if len(a.Skills) > 0 {
		return nil, errors.New("драйвер acp не выдаёт скиллы")
	}
	var system []byte
	if a.SystemPromptFile != "" {
		var err error
		if system, err = os.ReadFile(a.SystemPromptFile); err != nil {
			return nil, err
		}
	}
	cmd := agent.Command{Path: d.settings.Bin, Argv: slices.Clone(d.settings.Args), Env: append(slices.Clone(d.env), a.StageEnv()...),
		Dir: a.Cwd, Timeout: a.Timeout}
	out := protocol.Run(ctx, cmd, t, protocol.Options{Cwd: a.Cwd, Model: a.Model, Effort: a.Effort, Thinking: a.Thinking,
		Prompt: a.Prompt, SystemPrompt: string(system), Schema: a.Schema, Allow: a.Allow})
	if out.Cost == nil && out.Result != nil {
		out.Cost = d.settings.Prices.Total(out.Usage, func(model string) string { return model })
		out.Result.Cost = out.Cost
	}
	return out, nil
}

func (d *Driver) Limits(context.Context, string) (*agent.Limits, error) { return nil, nil }
