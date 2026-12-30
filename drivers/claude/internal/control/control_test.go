package control_test

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/drivers/claude/internal/control"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ask(models []drivers.Model, lines ...string) ([]drivers.ModelCheck, error) {
	d := control.NewModelDialog(models)
	for _, line := range lines {
		if _, done, err := d.Reply([]byte(line)); err != nil || done {
			return d.Checks(), err
		}
	}
	return nil, nil
}

func initAnswer(t *testing.T, account string) string {
	t.Helper()
	models, err := os.ReadFile("testdata/models.json")
	require.NoError(t, err)
	return `{"type":"control_response","response":{"subtype":"success","request_id":"init","response":{"models":` +
		string(models) + `,"account":` + account + `}}}`
}

func modelAnswer(i int, body string) string {
	return fmt.Sprintf(`{"type":"control_response","response":{"request_id":"model-%d",%s}}`, i, body)
}

func accepted(model string) string { return `"subtype":"success","response":{"model":"` + model + `"}` }

// Ответы о моделях приходят в обратном порядке: их связывает с моделями request_id. initialize приходит первым: обмен
// кончается не на первом ответе о модели, а на последнем.
func TestModelDialog(t *testing.T) {
	cases := []struct {
		name   string
		model  drivers.Model
		answer string
		want   drivers.ModelCheck
	}{
		{"поддерживаемое усилие", drivers.Model{Name: "opus", Effort: "xhigh"}, accepted("claude-opus-5-6"), drivers.ModelCheck{}},
		{"имени нет в списке, а модель есть: усилия от неё", drivers.Model{Name: "opus[1m]", Effort: "ultra"},
			accepted("claude-opus-5-6"),
			drivers.ModelCheck{Refused: drivers.RefusedEffort, Offered: []string{"low", "medium", "high", "xhigh", "max"}}},
		{"модели нет в списке: усилие не проверяется", drivers.Model{Name: "claude-opus-4-5", Effort: "ultra"},
			accepted("claude-opus-4-5"), drivers.ModelCheck{}},
		{"неподдерживаемое усилие", drivers.Model{Name: "claude-opus-4-6", Effort: "xhigh"}, accepted("claude-opus-4-6"),
			drivers.ModelCheck{Refused: drivers.RefusedEffort, Offered: []string{"low", "medium", "high", "max"}}},
		{"список не называет усилий модели", drivers.Model{Name: "claude-haiku-4-5-20251001", Effort: "high"},
			accepted("claude-haiku-4-5-20251001"), drivers.ModelCheck{}},
		{"неизвестная модель", drivers.Model{Name: "gemini-4-neon"},
			`"subtype":"error","error":"Model 'gemini-4-neon' not found","error_code":"not_found","model":"claude-opus-5-6"`,
			drivers.ModelCheck{Refused: drivers.RefusedModel,
				Offered: []string{"default", "opus", "claude-opus-4-6", "claude-haiku-4-5-20251001"}}},
	}
	var models []drivers.Model
	var lines []string
	for i, c := range cases {
		models = append(models, c.model)
		lines = append(lines, modelAnswer(i, c.answer))
	}
	lines = append(lines, initAnswer(t, `{"subscriptionType":"Claude Max","apiProvider":"firstParty"}`))
	slices.Reverse(lines)
	got, err := ask(models, lines...)
	require.NoError(t, err)
	require.Len(t, got, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) { assert.Equal(t, c.want, got[i]) })
	}
}

func TestModelDialogRequests(t *testing.T) {
	d := control.NewModelDialog([]drivers.Model{{Name: "opus[1m]", Effort: "high"}, {Name: "claude-opus-4-5"}})
	assert.JSONEq(t, `[
		{"type":"control_request","request_id":"init","request":{"subtype":"initialize"}},
		{"type":"control_request","request_id":"model-0","request":{"subtype":"set_model","model":"opus[1m]"}},
		{"type":"control_request","request_id":"model-1","request":{"subtype":"set_model","model":"claude-opus-4-5"}}
	]`, "["+strings.Join(d.Requests(), ",")+"]")
}

// Ответ о модели приходит раньше initialize: принятый псевдоним не кончает обмен, пока вход неизвестен.
func TestModelDialogSignIn(t *testing.T) {
	const apiKey = `{"tokenSource":"none","apiKeySource":"ANTHROPIC_API_KEY","apiProvider":"firstParty"}`
	opus := accepted("claude-opus-5-6")
	for _, c := range []struct {
		name, account, answer string
		want                  []drivers.ModelCheck
	}{
		{"вход ключом API", apiKey, opus, []drivers.ModelCheck{{}}},
		{"нет входа, а псевдоним принят", `{"tokenSource":"none","apiProvider":"firstParty"}`, opus, nil},
		{"claude не назвал входа", `null`, opus, nil},
		{"код отказа не not_found", apiKey,
			`"subtype":"error","error":"Authentication failed.","error_code":"auth_failed","model":"claude-opus-5-6"`, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := ask([]drivers.Model{{Name: "opus"}}, modelAnswer(0, c.answer), initAnswer(t, c.account))
			if c.want == nil {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, c.want, got)
		})
	}
}

func TestCommandSwitchesOffHooksAndUpdates(t *testing.T) {
	cmd := control.Command(drivers.Settings{Bin: "claude"}, []string{"DISABLE_AUTOUPDATER=0"})
	assert.Equal(t, `{"disableAllHooks":true}`, cmd.Argv[slices.Index(cmd.Argv, "--settings")+1])
	// Из повторённых переменных действует последняя.
	assert.Equal(t, "DISABLE_AUTOUPDATER=1", cmd.Env[len(cmd.Env)-1])
}
