// Package control описывает запуск Claude Code без промпта, составляет control-запросы к нему и разбирает ответы.
// Процесс запускает пакет claude.
package control

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
)

// Initialize — control-запрос, с которого начинается любой обмен с CLI. Остальным запросам нужен другой request_id,
// потому что по init узнаётся ответ на этот.
const Initialize = `{"type":"control_request","request_id":"init","request":{"subtype":"initialize"}}`

// Command возвращает команду, которая запускает Claude Code без промпта с окружением env (nil — окружение процесса) и
// пределом в минуту. Из settings берутся только Bin и Args. С этой командой CLI не запускает хуков, не обновляет себя и
// не сохраняет сессию.
func Command(settings drivers.Settings, env []string) agent.Command {
	if env == nil {
		env = os.Environ()
	}
	// Не передаём промпт, чтобы CLI отвечал только на control-запросы и не тратил токенов.
	args := append(slices.Clone(settings.Args), "-p", "--input-format", "stream-json", "--output-format", "stream-json",
		"--verbose", "--no-session-persistence", "--settings", `{"disableAllHooks":true}`)
	return agent.Command{Path: settings.Bin, Argv: args, Env: append(slices.Clone(env), "DISABLE_AUTOUPDATER=1"),
		Timeout: time.Minute}
}

// ModelDialog — один обмен с CLI о моделях. В ответе на initialize CLI называет свой вход и список моделей с их
// усилиями, а в ответе на set_model — принял ли он спрошенную модель.
type ModelDialog struct {
	asked   []drivers.Model
	init    *initResult
	answers map[int]modelAnswer
	checks  []drivers.ModelCheck
}

// NewModelDialog начинает обмен о моделях asked. Для каждого запуска CLI нужен свой обмен.
func NewModelDialog(asked []drivers.Model) *ModelDialog {
	return &ModelDialog{asked: asked, answers: map[int]modelAnswer{}}
}

// Requests возвращает все запросы обмена: initialize и по одному set_model на каждую модель.
func (d *ModelDialog) Requests() []string {
	requests := make([]string, 0, 1+len(d.asked))
	requests = append(requests, Initialize)
	for i, m := range d.asked {
		data, _ := json.Marshal(setModelRequest{
			Type:      "control_request",
			RequestID: fmt.Sprintf("model-%d", i),
			Request:   setModelPayload{Subtype: "set_model", Model: m.Name},
		})
		requests = append(requests, string(data))
	}
	return requests
}

// Reply разбирает строку stdout CLI. done — CLI ответил на все запросы, поэтому Checks готов. more всегда пуст, потому
// что все запросы уходят сразу. Строки, которые не отвечают на запросы обмена, Reply пропускает.
//
// Ошибка — CLI отказал на initialize, прислал ответ, который не разбирается, в нём нет входа или он не проверил хотя бы
// одну модель: отказал с кодом, отличным от not_found.
func (d *ModelDialog) Reply(line []byte) (more []string, done bool, err error) {
	var r controlResponse
	if json.Unmarshal(line, &r) != nil || r.Type != "control_response" {
		return nil, false, nil
	}
	if r.Response.RequestID == "init" {
		if r.Response.Subtype != "success" {
			return nil, false, errors.New("claude не ответил на initialize: " + r.Response.Error)
		}
		var res initResult
		if err := json.Unmarshal(r.Response.Response, &res); err != nil {
			return nil, false, err
		}
		d.init = &res
	} else if n, ok := strings.CutPrefix(r.Response.RequestID, "model-"); ok {
		i, err := strconv.Atoi(n)
		if err != nil || i < 0 || i >= len(d.asked) {
			return nil, false, nil
		}
		if _, seen := d.answers[i]; seen {
			return nil, false, nil
		}
		ans := modelAnswer{Subtype: r.Response.Subtype, Error: r.Response.Error, ErrorCode: r.Response.ErrorCode}
		if ans.Subtype == "success" {
			// Берём model из вложенного response, потому что уровнем выше CLI пишет её только при отказе, и это прежняя
			// модель сессии.
			var payload struct {
				Model string `json:"model"`
			}
			if err := json.Unmarshal(r.Response.Response, &payload); err != nil {
				return nil, false, err
			}
			ans.Model = payload.Model
		}
		d.answers[i] = ans
	}
	if d.init == nil || len(d.answers) < len(d.asked) {
		return nil, false, nil
	}
	if !d.init.Account.signedIn() {
		return nil, false, errors.New("в claude нет входа")
	}
	checks := make([]drivers.ModelCheck, len(d.asked))
	for i, m := range d.asked {
		if checks[i], err = check(m, d.init.Models, d.answers[i]); err != nil {
			return nil, false, err
		}
	}
	d.checks = checks
	return nil, true, nil
}

// Checks возвращает ответы о моделях в том порядке, в котором их получил NewModelDialog, и nil, пока Reply не вернул
// done.
func (d *ModelDialog) Checks() []drivers.ModelCheck { return d.checks }

type account struct {
	TokenSource  string `json:"tokenSource"`
	APIKeySource string `json:"apiKeySource"`
}

// Смотрим на оба поля, потому что при входе по подписке CLI не шлёт tokenSource вовсе, а с ключом API шлёт "none", как
// и без входа.
func (a *account) signedIn() bool {
	if a == nil {
		return false
	}
	return a.TokenSource != "none" || a.APIKeySource != ""
}

type listedModel struct {
	Value                 string   `json:"value"`
	ResolvedModel         string   `json:"resolvedModel"`
	SupportedEffortLevels []string `json:"supportedEffortLevels"`
}

type initResult struct {
	Models  []listedModel `json:"models"`
	Account *account      `json:"account"`
}

type modelAnswer struct {
	Subtype   string
	Model     string
	Error     string
	ErrorCode string
}

type controlResponse struct {
	Type     string `json:"type"`
	Response struct {
		Subtype   string          `json:"subtype"`
		RequestID string          `json:"request_id"`
		Error     string          `json:"error"`
		ErrorCode string          `json:"error_code"`
		Response  json.RawMessage `json:"response"`
	} `json:"response"`
}

type setModelRequest struct {
	Type      string          `json:"type"`
	RequestID string          `json:"request_id"`
	Request   setModelPayload `json:"request"`
}

type setModelPayload struct {
	Subtype string `json:"subtype"`
	Model   string `json:"model"`
}

func check(m drivers.Model, list []listedModel, a modelAnswer) (drivers.ModelCheck, error) {
	if a.Subtype != "success" {
		if a.ErrorCode == "not_found" {
			var offered []string
			if len(list) > 0 {
				offered = make([]string, len(list))
				for i, entry := range list {
					offered[i] = entry.Value
				}
			}
			return drivers.ModelCheck{Refused: drivers.RefusedModel, Offered: offered}, nil
		}
		return drivers.ModelCheck{}, fmt.Errorf("claude не проверил модель %q (%s): %s", m.Name, cmp.Or(a.ErrorCode, a.Subtype), a.Error)
	}
	if m.Effort == "" {
		return drivers.ModelCheck{}, nil
	}
	for _, entry := range list {
		if entry.ResolvedModel != a.Model {
			continue
		}
		if len(entry.SupportedEffortLevels) > 0 && !slices.Contains(entry.SupportedEffortLevels, m.Effort) {
			return drivers.ModelCheck{Refused: drivers.RefusedEffort, Offered: slices.Clone(entry.SupportedEffortLevels)}, nil
		}
		return drivers.ModelCheck{}, nil
	}
	return drivers.ModelCheck{}, nil
}
