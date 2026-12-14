package acp_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/drivers/acp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type discard struct{}

func (discard) Write(*agent.Event) {}
func (discard) Raw([]byte)         {}
func (discard) End()               {}

func TestSkillsRefused(t *testing.T) {
	quiet := slog.New(slog.DiscardHandler)
	d, err := acp.New(drivers.Settings{Bin: "true"}, drivers.Setup{Tmp: t.TempDir(), Logger: quiet})
	if err != nil {
		t.Fatal(err)
	}
	telemetry := agent.NewTelemetry("stage", nil, nil, t.TempDir(), discard{}, quiet)
	defer telemetry.Close()
	if _, err := d.Run(context.Background(), drivers.Args{Name: "stage", Skills: []string{"changelog"}}, telemetry); err == nil {
		t.Error("запуск со скиллами не сорван")
	}
}

func TestBinRequired(t *testing.T) {
	if _, err := acp.New(drivers.Settings{}, drivers.Setup{}); err == nil {
		t.Error("драйвер без программы агента создан")
	}
	if gaps := acp.Gaps(context.Background(), drivers.Settings{}, nil); len(gaps) == 0 {
		t.Error("нет пробела без программы агента")
	}
}

func TestDriverLimits(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	bin := filepath.Join(dir, "agent")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\ntouch '"+marker+"'\n"), 0o755))

	setup := drivers.Setup{
		Env:      map[string]string{"HOME": t.TempDir(), "PATH": "/usr/bin:/bin"},
		EnvOrder: []string{"HOME", "PATH"},
		StageBin: dir,
		Tmp:      dir,
		Logger:   slog.New(slog.DiscardHandler),
	}
	var d drivers.Driver
	d, err := acp.New(drivers.Settings{Bin: bin}, setup)
	require.NoError(t, err)

	limits, err := d.Limits(context.Background(), "any-model")
	require.NoError(t, err)
	assert.Nil(t, limits)
	_, statErr := os.Stat(marker)
	assert.ErrorIs(t, statErr, os.ErrNotExist)
}
