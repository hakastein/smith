package antigravity_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/drivers/antigravity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// checkModels спрашивает models у подменённого agy со скриптом script. В $LIST — путь списка моделей из testdata, в
// dir/calls — аргументы каждого запуска agy.
func checkModels(t *testing.T, dir, script string, models []drivers.Model) ([]drivers.ModelCheck, error) {
	t.Helper()
	bin := filepath.Join(dir, "agy")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\necho \"$@\" >> \"$CALLS\"\n"+script), 0o755))
	list, err := filepath.Abs("testdata/models.txt")
	require.NoError(t, err)
	env := []string{"PATH=/usr/bin:/bin", "CALLS=" + filepath.Join(dir, "calls"), "LIST=" + list}
	return antigravity.CheckModels(context.Background(), drivers.Settings{Bin: bin}, env, models)
}

func TestCheckModels(t *testing.T) {
	unknown := drivers.ModelCheck{Refused: drivers.RefusedModel,
		Offered: []string{"gemini-4-neon", "gemini-4-carbon", "gemini-pro-orchestrator-neon", "gemini-pro-orchestrator"}}
	cases := []struct {
		name  string
		model drivers.Model
		want  drivers.ModelCheck
	}{
		{"полный ID", drivers.Model{Name: "gemini-4-neon-high"}, drivers.ModelCheck{}},
		{"полный ID и то же усилие", drivers.Model{Name: "gemini-4-neon-high", Effort: "high"}, drivers.ModelCheck{}},
		{"полный ID и другое усилие", drivers.Model{Name: "gemini-4-neon-high", Effort: "low"},
			drivers.ModelCheck{Refused: drivers.RefusedEffort, Offered: []string{"high"}}},
		{"модель без усилия", drivers.Model{Name: "gemini-4-neon"}, drivers.ModelCheck{}},
		{"модель и усилие", drivers.Model{Name: "gemini-4-neon", Effort: "xhigh"}, drivers.ModelCheck{}},
		{"неподдерживаемое усилие: предложены по возрастанию", drivers.Model{Name: "gemini-4-neon", Effort: "max"},
			drivers.ModelCheck{Refused: drivers.RefusedEffort, Offered: []string{"low", "medium", "high", "xhigh"}}},
		{"усилие есть только у другой модели", drivers.Model{Name: "gemini-4-carbon", Effort: "xhigh"},
			drivers.ModelCheck{Refused: drivers.RefusedEffort, Offered: []string{"low", "medium", "high"}}},
		{"у модели нет усилий", drivers.Model{Name: "gemini-pro-orchestrator"}, drivers.ModelCheck{}},
		{"усилие для модели без усилий", drivers.Model{Name: "gemini-pro-orchestrator", Effort: "high"},
			drivers.ModelCheck{Refused: drivers.RefusedEffort}},
		{"неизвестная модель", drivers.Model{Name: "neon"}, unknown},
		{"полный ID с усилием, которого у модели нет", drivers.Model{Name: "gemini-4-carbon-xhigh"}, unknown},
	}
	var models []drivers.Model
	for _, c := range cases {
		models = append(models, c.model)
	}
	dir := t.TempDir()

	got, err := checkModels(t, dir, `cat "$LIST"`, models)
	require.NoError(t, err)
	require.Len(t, got, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) { assert.Equal(t, c.want, got[i]) })
	}

	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	require.NoError(t, err)
	assert.Equal(t, "models\n", string(calls), "один запуск на все модели")
}

func TestCheckModelsError(t *testing.T) {
	cases := []struct{ name, script string }{
		// Список напечатан, чтобы ошибку давал только код выхода.
		{"нет входа: agy вышел с кодом 1", `cat "$LIST"; exit 1`},
		{"в выводе нет ID", `echo 'No models available'`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := checkModels(t, t.TempDir(), c.script, []drivers.Model{{Name: "gemini-4-neon"}})
			assert.Error(t, err)
			assert.Nil(t, got)
		})
	}
}
