package claude_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/drivers/claude"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// checkModels спрашивает models у подменённого claude со входом account; answers — его ответы на set_model. В dir он
// оставляет запросы всех запусков (requests), окружение (env) и аргументы (argv).
//
// CheckModels убивает CLI, получив все ответы, поэтому ответ о последней модели ждёт её запроса: к этому времени
// записаны все. Остальные ответы печатаются сразу, чтобы запуск на каждую модель ронял тест, а не ждал минуту.
func checkModels(t *testing.T, dir, account string, models []drivers.Model, answers []string) ([]drivers.ModelCheck, error) {
	t.Helper()
	bin := writeScript(t, dir, "claude", `env -0 > "$DIR/env"
printf '%s\0' "$@" > "$DIR/argv"
read -r line
printf '%s\n' "$line" >> "$DIR/requests"
printf '%s\n' "$FIRST"
sed "/\"$LAST_ID\"/q" >> "$DIR/requests"
printf '%s\n' "$LAST"
`)
	last := len(answers) - 1
	first := []string{initAnswer(t, account)}
	for i, answer := range answers[:last] {
		first = append(first, modelAnswer(i, answer))
	}
	slices.Reverse(first) // порядок ответов CLI не важен: их связывает request_id
	env := []string{"PATH=/usr/bin:/bin", "DIR=" + dir, "FIRST=" + strings.Join(first, "\n"),
		fmt.Sprintf("LAST_ID=model-%d", last), "LAST=" + modelAnswer(last, answers[last])}
	return claude.CheckModels(context.Background(), drivers.Settings{Bin: bin}, env, models)
}

// sentRequests — запросы всех запусков из dir одним массивом JSON.
func sentRequests(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "requests"))
	require.NoError(t, err)
	return "[" + strings.ReplaceAll(strings.TrimSpace(string(data)), "\n", ",") + "]"
}

func initAnswer(t *testing.T, account string) string {
	t.Helper()
	models, err := os.ReadFile("testdata/models.json")
	require.NoError(t, err)
	return `{"type":"control_response","response":{"subtype":"success","request_id":"init","response":{"models":` +
		strings.ReplaceAll(string(models), "\n", "") + `,"account":` + account + `}}}`
}

func modelAnswer(i int, body string) string {
	return fmt.Sprintf(`{"type":"control_response","response":{"request_id":"model-%d",%s}}`, i, body)
}

func TestCheckModels(t *testing.T) {
	cases := []struct {
		name   string
		model  drivers.Model
		answer string
		want   drivers.ModelCheck
	}{
		{"псевдоним без усилия", drivers.Model{Name: "opus"},
			`"subtype":"success","response":{"model":"claude-opus-5-6"}`,
			drivers.ModelCheck{}},
		{"поддерживаемое усилие", drivers.Model{Name: "opus", Effort: "xhigh"},
			`"subtype":"success","response":{"model":"claude-opus-5-6"}`,
			drivers.ModelCheck{}},
		{"имени нет в списке, а модель есть: усилия от неё", drivers.Model{Name: "opus[1m]", Effort: "ultra"},
			`"subtype":"success","response":{"model":"claude-opus-5-6"}`,
			drivers.ModelCheck{Refused: drivers.RefusedEffort, Offered: []string{"low", "medium", "high", "xhigh", "max"}}},
		{"модели нет в списке: усилие не проверяется", drivers.Model{Name: "claude-opus-4-5", Effort: "ultra"},
			`"subtype":"success","response":{"model":"claude-opus-4-5"}`,
			drivers.ModelCheck{}},
		{"неподдерживаемое усилие", drivers.Model{Name: "claude-opus-4-6", Effort: "xhigh"},
			`"subtype":"success","response":{"model":"claude-opus-4-6"}`,
			drivers.ModelCheck{Refused: drivers.RefusedEffort, Offered: []string{"low", "medium", "high", "max"}}},
		{"список не называет усилий модели", drivers.Model{Name: "claude-haiku-4-5-20251001", Effort: "high"},
			`"subtype":"success","response":{"model":"claude-haiku-4-5-20251001"}`,
			drivers.ModelCheck{}},
		{"неизвестная модель", drivers.Model{Name: "gemini-4-neon"},
			`"subtype":"error","error":"Model 'gemini-4-neon' not found","error_code":"not_found","model":"claude-opus-5-6"`,
			drivers.ModelCheck{Refused: drivers.RefusedModel,
				Offered: []string{"default", "opus", "claude-opus-4-6", "claude-haiku-4-5-20251001"}}},
	}
	var models []drivers.Model
	var answers []string
	want := []string{`{"type":"control_request","request_id":"init","request":{"subtype":"initialize"}}`}
	for i, c := range cases {
		models = append(models, c.model)
		answers = append(answers, c.answer)
		want = append(want, fmt.Sprintf(
			`{"type":"control_request","request_id":"model-%d","request":{"subtype":"set_model","model":%q}}`, i, c.model.Name))
	}
	dir := t.TempDir()

	got, err := checkModels(t, dir, `{"subscriptionType":"Claude Max","apiProvider":"firstParty"}`, models, answers)
	require.NoError(t, err)
	require.Len(t, got, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) { assert.Equal(t, c.want, got[i]) })
	}

	t.Run("один запуск спрашивает о каждой модели", func(t *testing.T) {
		assert.JSONEq(t, "["+strings.Join(want, ",")+"]", sentRequests(t, dir))
	})
	t.Run("хуки и самообновление выключены", func(t *testing.T) {
		assert.Contains(t, strings.Join(readArgv(t, filepath.Join(dir, "argv")), " "), `--settings {"disableAllHooks":true}`)
		assert.Equal(t, "1", readEnv(t, filepath.Join(dir, "env"))["DISABLE_AUTOUPDATER"])
	})
}

func TestCheckModelsError(t *testing.T) {
	const (
		apiKey   = `{"tokenSource":"none","apiKeySource":"ANTHROPIC_API_KEY","apiProvider":"firstParty"}`
		accepted = `"subtype":"success","response":{"model":"claude-opus-5-6"}`
	)
	cases := []struct {
		name, account, answer string
		wantErr               bool
	}{
		{"вход ключом API", apiKey, accepted, false},
		{"нет входа, а псевдоним принят", `{"tokenSource":"none","apiProvider":"firstParty"}`, accepted, true},
		{"claude не назвал входа", `null`, accepted, true},
		{"код отказа не not_found", apiKey,
			`"subtype":"error","error":"Authentication failed.","error_code":"auth_failed","model":"claude-opus-5-6"`, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := checkModels(t, t.TempDir(), c.account, []drivers.Model{{Name: "opus"}}, []string{c.answer})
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
