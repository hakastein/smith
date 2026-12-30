package appserver_test

import (
	"os"
	"strings"
	"testing"

	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/drivers/codex/internal/appserver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const signedIn = `{"id":2,"result":{"account":{"type":"chatgpt","planType":"pro"},"requiresOpenaiAuth":true}}`

func ask(models []drivers.Model, lines ...string) (sent []string, checks []drivers.ModelCheck, err error) {
	d := appserver.NewModelDialog(models)
	sent = d.Requests()
	for _, line := range lines {
		more, done, err := d.Reply([]byte(line))
		if err != nil || done {
			return sent, d.Checks(), err
		}
		sent = append(sent, more...)
	}
	return sent, nil, nil
}

func page(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	require.NoError(t, err)
	return string(data)
}

// Вход приходит между страницами: обмен кончается не на нём, а на последней странице.
func TestModelDialog(t *testing.T) {
	first, last := page(t, "model-list-1.json"), page(t, "model-list-2.json")
	cases := []struct {
		name  string
		model drivers.Model
		want  drivers.ModelCheck
	}{
		{"неизвестная модель: скрытые не предлагаются", drivers.Model{Name: "gpt-5.4"},
			drivers.ModelCheck{Refused: drivers.RefusedModel,
				Offered: []string{"gpt-6.3-astra", "gpt-6.2-astra", "gpt-6.2-sol", "gpt-6-luna"}}},
		{"модель второй страницы с усилием", drivers.Model{Name: "gpt-6.2-sol", Effort: "ultra"}, drivers.ModelCheck{}},
		{"неподдерживаемое усилие", drivers.Model{Name: "gpt-6-luna", Effort: "ultra"},
			drivers.ModelCheck{Refused: drivers.RefusedEffort, Offered: []string{"low", "medium", "high", "xhigh", "max"}}},
		{"скрытая модель без усилия", drivers.Model{Name: "gpt-reserve"}, drivers.ModelCheck{}},
	}
	var models []drivers.Model
	for _, c := range cases {
		models = append(models, c.model)
	}
	sent, got, err := ask(models, first, signedIn, last)
	require.NoError(t, err)
	require.Len(t, got, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) { assert.Equal(t, c.want, got[i]) })
	}

	t.Run("запросы", func(t *testing.T) {
		assert.JSONEq(t, `[
			{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"smith","version":"0"}}},
			{"jsonrpc":"2.0","method":"initialized"},
			{"jsonrpc":"2.0","id":2,"method":"account/read","params":{}},
			{"jsonrpc":"2.0","id":3,"method":"model/list","params":{"includeHidden":true}},
			{"jsonrpc":"2.0","id":4,"method":"model/list","params":{"includeHidden":true,"cursor":"2"}}
		]`, "["+strings.Join(sent, ",")+"]")
	})
}

// Ответ account/read приходит последним: без входа codex успевает отдать встроенный каталог раньше. Только ошибка второй
// страницы приходит после него: первая страница не кончает обмен и при известном входе.
func TestModelDialogError(t *testing.T) {
	first, last := page(t, "model-list-1.json"), page(t, "model-list-2.json")
	for _, c := range []struct {
		name  string
		lines []string
		want  []drivers.ModelCheck
	}{
		{"есть вход", []string{first, last, signedIn}, []drivers.ModelCheck{{}}},
		{"нет входа", []string{first, last, `{"id":2,"result":{"account":null,"requiresOpenaiAuth":true}}`}, nil},
		{"свой провайдер", []string{first, last, `{"id":2,"result":{"account":null,"requiresOpenaiAuth":false}}`}, nil},
		{"каталог отдан не целиком",
			[]string{signedIn, first, `{"id":4,"error":{"code":-32603,"message":"internal error"}}`}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, got, err := ask([]drivers.Model{{Name: "gpt-6.3-astra"}}, c.lines...)
			if c.want == nil {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, c.want, got)
		})
	}
}
