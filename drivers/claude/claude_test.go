package claude_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/drivers/claude"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type discard struct{}

func (discard) Write(*agent.Event) {}
func (discard) Raw([]byte)         {}
func (discard) End()               {}

var quiet = slog.New(slog.DiscardHandler)

func writeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755))
	return path
}

func readEnv(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	out := map[string]string{}
	for _, entry := range strings.Split(string(data), "\x00") {
		if entry == "" {
			continue
		}
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			out[k] = v
		}
	}
	return out
}

func gapIDs(gaps []drivers.Gap) []string {
	ids := make([]string, len(gaps))
	for i, g := range gaps {
		ids[i] = g.ID
	}
	return ids
}

func runStage(t *testing.T, d *claude.Driver, name, cwd string) {
	t.Helper()
	telemetry := agent.NewTelemetry(name, nil, nil, cwd, discard{}, quiet)
	defer telemetry.Close()
	_, err := d.Run(context.Background(), drivers.Args{Name: name, Model: "model", Effort: "low", Cwd: cwd}, telemetry)
	require.NoError(t, err)
}

func TestGapsProfile(t *testing.T) {
	bin := writeScript(t, t.TempDir(), "claude", "exit 0\n")

	t.Run("каталог профиля", func(t *testing.T) {
		profDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(profDir, ".credentials.json"), []byte("{}"), 0o600))
		env := map[string]string{"HOME": t.TempDir()}
		gaps := claude.Gaps(context.Background(), drivers.Settings{
			Bin: bin,
			Env: [][2]string{{"CLAUDE_CONFIG_DIR", profDir}},
		}, env)
		assert.Empty(t, gaps)
	})

	t.Run("токен профиля", func(t *testing.T) {
		env := map[string]string{"HOME": t.TempDir()}
		gaps := claude.Gaps(context.Background(), drivers.Settings{
			Bin: bin,
			Env: [][2]string{{"CLAUDE_CODE_OAUTH_TOKEN", "prof-tok"}},
		}, env)
		assert.Empty(t, gaps)
	})

	t.Run("без отката на окружение", func(t *testing.T) {
		baseHome := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(baseHome, ".claude"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(baseHome, ".claude", ".credentials.json"), []byte("{}"), 0o600))
		env := map[string]string{"HOME": baseHome, "ANTHROPIC_API_KEY": "base-key"}
		gaps := claude.Gaps(context.Background(), drivers.Settings{
			Bin: bin,
			Env: [][2]string{{"CLAUDE_CONFIG_DIR", t.TempDir()}},
		}, env)
		assert.Equal(t, []string{"auth-claude"}, gapIDs(gaps))
	})
}

func TestTwoInstancesIsolated(t *testing.T) {
	dir := t.TempDir()
	envFileA := filepath.Join(dir, "env-a")
	envFileB := filepath.Join(dir, "env-b")
	binA := writeScript(t, dir, "claude-a", "env -0 > '"+envFileA+"'\n")
	binB := writeScript(t, dir, "claude-b", "env -0 > '"+envFileB+"'\n")

	cfgA := t.TempDir()
	cfgB := t.TempDir()
	setup := drivers.Setup{
		Env:      map[string]string{"HOME": t.TempDir(), "PATH": "/usr/bin:/bin", "ANTHROPIC_API_KEY": "base-key"},
		EnvOrder: []string{"HOME", "PATH", "ANTHROPIC_API_KEY"},
		StageBin: dir,
		Tmp:      dir,
		Logger:   quiet,
	}

	dA, err := claude.New(drivers.Settings{
		Bin: binA,
		Env: [][2]string{{"CLAUDE_CONFIG_DIR", cfgA}, {"CLAUDE_CODE_OAUTH_TOKEN", "tok-a"}},
	}, setup)
	require.NoError(t, err)
	dB, err := claude.New(drivers.Settings{
		Bin: binB,
		Env: [][2]string{{"CLAUDE_CONFIG_DIR", cfgB}, {"CLAUDE_CODE_OAUTH_TOKEN", "tok-b"}},
	}, setup)
	require.NoError(t, err)

	runStage(t, dA, "stage-a", dir)
	runStage(t, dB, "stage-b", dir)

	envA := readEnv(t, envFileA)
	assert.Equal(t, cfgA, envA["CLAUDE_CONFIG_DIR"])
	assert.Equal(t, "tok-a", envA["CLAUDE_CODE_OAUTH_TOKEN"])
	assert.NotContains(t, envA, "ANTHROPIC_API_KEY")

	envB := readEnv(t, envFileB)
	assert.Equal(t, cfgB, envB["CLAUDE_CONFIG_DIR"])
	assert.Equal(t, "tok-b", envB["CLAUDE_CODE_OAUTH_TOKEN"])
	assert.NotContains(t, envB, "ANTHROPIC_API_KEY")
}

func TestDefaultWithoutProfile(t *testing.T) {
	t.Run("заданный CLAUDE_CONFIG_DIR", func(t *testing.T) {
		dir := t.TempDir()
		envFile := filepath.Join(dir, "env")
		bin := writeScript(t, dir, "claude", "env -0 > '"+envFile+"'\n")
		extDir := t.TempDir()
		setup := drivers.Setup{
			Env:      map[string]string{"HOME": t.TempDir(), "PATH": "/usr/bin:/bin", "CLAUDE_CONFIG_DIR": extDir},
			EnvOrder: []string{"HOME", "PATH", "CLAUDE_CONFIG_DIR"},
			StageBin: dir,
			Tmp:      dir,
			Logger:   quiet,
		}
		d, err := claude.New(drivers.Settings{Bin: bin}, setup)
		require.NoError(t, err)
		runStage(t, d, "stage", dir)

		got := readEnv(t, envFile)
		assert.Equal(t, extDir, got["CLAUDE_CONFIG_DIR"])
	})

	t.Run("приватный каталог с копией кредов", func(t *testing.T) {
		dir := t.TempDir()
		envFile := filepath.Join(dir, "env")
		bin := writeScript(t, dir, "claude", "env -0 > '"+envFile+"'\n")
		home := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(home, ".claude"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte(`{"token":"base"}`), 0o600))

		setup := drivers.Setup{
			Env:      map[string]string{"HOME": home, "PATH": "/usr/bin:/bin"},
			EnvOrder: []string{"HOME", "PATH"},
			StageBin: dir,
			Tmp:      dir,
			Logger:   quiet,
		}
		d, err := claude.New(drivers.Settings{Bin: bin}, setup)
		require.NoError(t, err)
		runStage(t, d, "stage", dir)

		got := readEnv(t, envFile)
		cfgDir := got["CLAUDE_CONFIG_DIR"]
		require.NotEmpty(t, cfgDir)
		assert.NotEqual(t, filepath.Join(home, ".claude"), cfgDir)
		data, err := os.ReadFile(filepath.Join(cfgDir, ".credentials.json"))
		require.NoError(t, err)
		assert.Equal(t, `{"token":"base"}`, string(data))
	})
}
