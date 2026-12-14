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

func readArgv(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}

func TestDriverLimits(t *testing.T) {
	t.Run("профиль экземпляра", func(t *testing.T) {
		dir := t.TempDir()
		envFile := filepath.Join(dir, "env")
		argvFile := filepath.Join(dir, "argv")
		resp := `{"type":"control_response","response":{"subtype":"success","request_id":"usage","response":{"rate_limits_available":true,"rate_limits":{"five_hour":{"utilization":35,"resets_at":"2026-05-01T12:00:00Z"}}}}}`
		bin := writeScript(t, dir, "claude",
			"read -r _ && read -r _\n"+
				"env -0 > '"+envFile+"'\n"+
				"printf '%s\\0' \"$@\" > '"+argvFile+"'\n"+
				"printf '%s\\n' '"+resp+"'\n")

		profDir := t.TempDir()
		setup := drivers.Setup{
			Env:      map[string]string{"HOME": t.TempDir(), "PATH": "/usr/bin:/bin", "ANTHROPIC_API_KEY": "base-key"},
			EnvOrder: []string{"HOME", "PATH", "ANTHROPIC_API_KEY"},
			StageBin: dir,
			Tmp:      dir,
			Logger:   quiet,
		}
		var d drivers.Driver
		d, err := claude.New(drivers.Settings{
			Bin: bin,
			Env: [][2]string{{"CLAUDE_CONFIG_DIR", profDir}},
		}, setup)
		require.NoError(t, err)

		limits, err := d.Limits(context.Background(), "")
		require.NoError(t, err)
		require.NotNil(t, limits)
		require.NotNil(t, limits.Status)
		assert.Equal(t, "allowed", *limits.Status)
		require.Contains(t, limits.Windows, "five_hour")
		assert.Equal(t, 35.0, limits.Windows["five_hour"].UsedPercent)
		require.NotNil(t, limits.Windows["five_hour"].ResetsAt)

		gotEnv := readEnv(t, envFile)
		assert.Equal(t, profDir, gotEnv["CLAUDE_CONFIG_DIR"])
		assert.NotContains(t, gotEnv, "ANTHROPIC_API_KEY")
		assert.Equal(t, "1", gotEnv["DISABLE_AUTOUPDATER"])

		gotArgv := readArgv(t, argvFile)
		assert.Contains(t, gotArgv, "--no-session-persistence")
	})

	t.Run("вход ключом API", func(t *testing.T) {
		dir := t.TempDir()
		resp := `{"type":"control_response","response":{"subtype":"success","request_id":"usage","response":{"rate_limits_available":false}}}`
		bin := writeScript(t, dir, "claude",
			"read -r _ && read -r _\n"+
				"printf '%s\\n' '"+resp+"'\n")

		setup := drivers.Setup{
			Env:      map[string]string{"HOME": t.TempDir(), "PATH": "/usr/bin:/bin"},
			EnvOrder: []string{"HOME", "PATH"},
			StageBin: dir,
			Tmp:      dir,
			Logger:   quiet,
		}
		d, err := claude.New(drivers.Settings{
			Bin: bin,
			Env: [][2]string{{"ANTHROPIC_API_KEY", "test-key"}},
		}, setup)
		require.NoError(t, err)

		_, err = d.Limits(context.Background(), "")
		require.Error(t, err)
	})
}

func TestRunRateLimitEvent(t *testing.T) {
	int64Ptr := func(v int64) *int64 { return &v }
	strPtr := func(v string) *string { return &v }

	cases := []struct {
		name         string
		line         string
		wantStatus   *string
		wantReason   *string
		wantResetsAt *int64
		wantWindows  map[string]agent.Window
	}{
		{
			name:       "unifiedWindows",
			line:       `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","unifiedWindows":{"five_hour":{"utilization":0.42,"resetsAt":1700003600},"seven_day":{"utilization":0.15,"resetsAt":1700500000}}}}`,
			wantStatus: strPtr("allowed"),
			wantWindows: map[string]agent.Window{
				"five_hour": {UsedPercent: 42, ResetsAt: int64Ptr(1700003600)},
				"seven_day": {UsedPercent: 15, ResetsAt: int64Ptr(1700500000)},
			},
		},
		{
			name:         "без unifiedWindows по rateLimitType",
			line:         `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","rateLimitType":"five_hour","utilization":0.65,"resetsAt":1700003600}}`,
			wantStatus:   strPtr("allowed"),
			wantResetsAt: int64Ptr(1700003600),
			wantWindows: map[string]agent.Window{
				"five_hour": {UsedPercent: 65, ResetsAt: int64Ptr(1700003600)},
			},
		},
		{
			name:         "статус rejected",
			line:         `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","errorCode":"rate_limit_exceeded","rateLimitType":"seven_day","utilization":1.0,"resetsAt":1700007200}}`,
			wantStatus:   strPtr("rejected"),
			wantReason:   strPtr("rate_limit_exceeded"),
			wantResetsAt: int64Ptr(1700007200),
			wantWindows: map[string]agent.Window{
				"seven_day": {UsedPercent: 100, ResetsAt: int64Ptr(1700007200)},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := writeScript(t, dir, "claude", "printf '%s\\n' '"+tc.line+"'\n")
			setup := drivers.Setup{
				Env:      map[string]string{"HOME": t.TempDir(), "PATH": "/usr/bin:/bin"},
				EnvOrder: []string{"HOME", "PATH"},
				StageBin: dir,
				Tmp:      dir,
				Logger:   quiet,
			}
			d, err := claude.New(drivers.Settings{Bin: bin}, setup)
			require.NoError(t, err)

			telemetry := agent.NewTelemetry("stage", nil, nil, dir, discard{}, quiet)
			defer telemetry.Close()
			out, err := d.Run(context.Background(), drivers.Args{Name: "stage", Model: "model", Effort: "low", Cwd: dir}, telemetry)
			require.NoError(t, err)
			require.NotNil(t, out.Limits)
			assert.Equal(t, tc.wantStatus, out.Limits.Status)
			assert.Equal(t, tc.wantReason, out.Limits.Reason)
			assert.Equal(t, tc.wantResetsAt, out.ResetsAt)
			assert.Equal(t, tc.wantWindows, out.Limits.Windows)
		})
	}
}
