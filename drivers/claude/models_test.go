package claude_test

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/drivers/claude"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// checkModels спрашивает models у подменённого claude: прочитав весь запрос, тот печатает answers.
func checkModels(t *testing.T, models []drivers.Model, answers []string) ([]drivers.ModelCheck, error) {
	t.Helper()
	bin := writeScript(t, t.TempDir(), "claude",
		fmt.Sprintf("head -n %d > /dev/null\n", 1+len(models))+`printf '%s\n' "$ANSWERS"`)
	env := []string{"PATH=/usr/bin:/bin", "ANSWERS=" + strings.Join(answers, "\n")}
	return claude.CheckModels(context.Background(), drivers.Settings{Bin: bin}, env, models)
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
	answers := []string{initAnswer(t, `{"subscriptionType":"Claude Max","apiProvider":"firstParty"}`)}
	for i, c := range cases {
		models = append(models, c.model)
		answers = append(answers, modelAnswer(i, c.answer))
	}
	slices.Reverse(answers) // порядок ответов CLI не важен: их связывает request_id

	got, err := checkModels(t, models, answers)
	require.NoError(t, err)
	require.Len(t, got, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) { assert.Equal(t, c.want, got[i]) })
	}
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
			got, err := checkModels(t, []drivers.Model{{Name: "opus"}},
				[]string{initAnswer(t, c.account), modelAnswer(0, c.answer)})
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
