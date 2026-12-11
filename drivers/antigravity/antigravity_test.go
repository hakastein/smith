package antigravity_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/drivers/antigravity"
)

type discard struct{}

func (discard) Write(*agent.Event) {}
func (discard) Raw([]byte)         {}
func (discard) End()               {}

var quiet = slog.New(slog.DiscardHandler)

func start(t *testing.T, dir string, a drivers.Args, script string) (*agent.Outcome, error) {
	t.Helper()
	bin := filepath.Join(dir, "agy")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	d, err := antigravity.New(drivers.Settings{Bin: bin}, drivers.Setup{Env: map[string]string{"HOME": dir, "PATH": "/usr/bin:/bin"},
		EnvOrder: []string{"HOME", "PATH"}, StageBin: dir, Tmp: dir, Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	a.Name, a.Model, a.Effort, a.Cwd = "stage", "model", "low", dir
	telemetry := agent.NewTelemetry(a.Name, nil, nil, dir, discard{}, quiet)
	defer telemetry.Close()
	return d.Run(context.Background(), a, telemetry)
}

func copyHome(t *testing.T, a drivers.Args, rel string) []byte {
	t.Helper()
	dir := t.TempDir()
	if _, err := start(t, dir, a, `cp "$HOME/`+rel+`" '`+filepath.Join(dir, "copy")+"'\n"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "copy"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type settings struct {
	Sandbox     bool `json:"enableTerminalSandbox"`
	Permissions struct {
		Allow []string `json:"allow"`
		Deny  []string `json:"deny"`
	} `json:"permissions"`
}

func TestSandboxSettings(t *testing.T) {
	const file = ".gemini/antigravity-cli/settings.json"
	var strict, readOnly settings
	if err := json.Unmarshal(copyHome(t, drivers.Args{Allow: []string{"git log"}}, file), &strict); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(copyHome(t, drivers.Args{Allow: []string{"git log"}, Sandbox: drivers.Sandbox{ReadOnlyCLI: true}}, file), &readOnly); err != nil {
		t.Fatal(err)
	}
	if !strict.Sandbox || slices.ContainsFunc(strict.Permissions.Allow, func(rule string) bool { return strings.HasPrefix(rule, "command(") }) {
		t.Errorf("строгая песочница: %+v", strict)
	}
	if readOnly.Sandbox || !slices.Contains(readOnly.Permissions.Allow, "command(git log)") {
		t.Errorf("ReadOnlyCLI: %+v", readOnly)
	}
	for _, s := range []settings{strict, readOnly} {
		if !slices.Contains(s.Permissions.Deny, "write_file(*)") {
			t.Errorf("запись не закрыта: %+v", s)
		}
	}
}

func TestStageAgent(t *testing.T) {
	const file = ".gemini/config/agents/smith.md"
	prompt := filepath.Join(t.TempDir(), "system.md")
	if err := os.WriteFile(prompt, []byte("общие материалы"), 0o666); err != nil {
		t.Fatal(err)
	}
	off := string(copyHome(t, drivers.Args{SystemPromptFile: prompt}, file))
	on := string(copyHome(t, drivers.Args{Subagents: true}, file))
	if strings.Contains(off, "invoke_subagent") || !strings.Contains(on, "invoke_subagent") {
		t.Errorf("инструменты субагентов: без разрешения %q, с разрешением %q", off, on)
	}
	if !strings.HasSuffix(off, "\n---\nобщие материалы") {
		t.Errorf("системного промпта нет в агенте: %q", off)
	}
	if _, err := start(t, t.TempDir(), drivers.Args{SystemPromptFile: prompt + ".missing"}, "cat > /dev/null\n"); err == nil {
		t.Error("запуск с отсутствующим файлом системного промпта не сорван")
	}
}

func TestNoAutoUpdate(t *testing.T) {
	for _, sandbox := range []drivers.Sandbox{{}, {ReadOnlyCLI: true}} {
		dir := t.TempDir()
		if _, err := start(t, dir, drivers.Args{Sandbox: sandbox}, `printf %s "$AGY_CLI_DISABLE_AUTO_UPDATE" > '`+filepath.Join(dir, "env")+"'\n"); err != nil {
			t.Fatal(err)
		}
		if data, _ := os.ReadFile(filepath.Join(dir, "env")); string(data) != "true" {
			t.Errorf("%+v: AGY_CLI_DISABLE_AUTO_UPDATE=%q", sandbox, data)
		}
	}
}
