package codex_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/drivers/codex"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const signedIn = `{"id":2,"result":{"account":{"type":"chatgpt","planType":"pro"},"requiresOpenaiAuth":true}}`

func checkModels(t *testing.T, dir string, models []drivers.Model, first, second string) ([]drivers.ModelCheck, error) {
	t.Helper()
	bin := writeScript(t, dir, "codex", `head -n 4 >> "$REQUESTS"
printf '%s\n' "$FIRST"
head -n 1 >> "$REQUESTS"
printf '%s\n' "$SECOND"
`)
	env := []string{"PATH=/usr/bin:/bin", "REQUESTS=" + filepath.Join(dir, "requests"), "FIRST=" + first, "SECOND=" + second}
	return codex.CheckModels(context.Background(), drivers.Settings{Bin: bin}, env, models)
}

// modelPages — ответы на model/list: страница с nextCursor и последняя.
func modelPages(t *testing.T) (first, last string) {
	t.Helper()
	pages := [2]string{}
	for i, name := range []string{"model-list-1.json", "model-list-2.json"} {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		require.NoError(t, err)
		pages[i] = strings.TrimSpace(string(data))
	}
	return pages[0], pages[1]
}

func TestCheckModels(t *testing.T) {
	cases := []struct {
		name  string
		model drivers.Model
		want  drivers.ModelCheck
	}{
		{"модель без усилия", drivers.Model{Name: "gpt-6.3-astra"}, drivers.ModelCheck{}},
		{"неизвестная модель: скрытые не предлагаются", drivers.Model{Name: "gpt-5.4"},
			drivers.ModelCheck{Refused: drivers.RefusedModel,
				Offered: []string{"gpt-6.3-astra", "gpt-6.2-astra", "gpt-6.2-sol", "gpt-6-luna"}}},
		{"модель второй страницы с усилием", drivers.Model{Name: "gpt-6.2-sol", Effort: "ultra"}, drivers.ModelCheck{}},
		{"неподдерживаемое усилие", drivers.Model{Name: "gpt-6-luna", Effort: "ultra"},
			drivers.ModelCheck{Refused: drivers.RefusedEffort, Offered: []string{"low", "medium", "high", "xhigh", "max"}}},
		{"скрытая модель", drivers.Model{Name: "gpt-reserve"}, drivers.ModelCheck{}},
	}
	var models []drivers.Model
	for _, c := range cases {
		models = append(models, c.model)
	}
	dir := t.TempDir()
	first, last := modelPages(t)

	got, err := checkModels(t, dir, models, signedIn+"\n"+first, last)
	require.NoError(t, err)
	require.Len(t, got, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) { assert.Equal(t, c.want, got[i]) })
	}

	t.Run("один запуск запрашивает обе страницы со скрытыми моделями", func(t *testing.T) {
		requests, err := os.ReadFile(filepath.Join(dir, "requests"))
		require.NoError(t, err)
		var params []map[string]any
		for line := range strings.Lines(string(requests)) {
			var r struct {
				Method string
				Params map[string]any
			}
			require.NoError(t, json.Unmarshal([]byte(line), &r))
			if r.Method == "model/list" {
				params = append(params, r.Params)
			}
		}
		assert.Equal(t, []map[string]any{{"includeHidden": true}, {"includeHidden": true, "cursor": "2"}}, params)
	})
}

// Ответ account/read приходит последним: без входа codex успевает отдать встроенный каталог раньше.
func TestCheckModelsError(t *testing.T) {
	first, last := modelPages(t)
	cases := []struct {
		name, last, account string
		wantErr             bool
	}{
		{"есть вход", last, signedIn, false},
		{"нет входа", last, `{"id":2,"result":{"account":null,"requiresOpenaiAuth":true}}`, true},
		{"свой провайдер", last, `{"id":2,"result":{"account":null,"requiresOpenaiAuth":false}}`, true},
		{"каталог отдан не целиком", `{"id":4,"error":{"code":-32603,"message":"internal error"}}`, signedIn, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := checkModels(t, t.TempDir(), []drivers.Model{{Name: "gpt-6.3-astra"}}, first, c.last+"\n"+c.account)
			if c.wantErr {
				assert.Error(t, err)
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, []drivers.ModelCheck{{}}, got)
		})
	}
}
