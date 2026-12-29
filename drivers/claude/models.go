package claude

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/internal/launch"
)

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

// CheckModels спрашивает у Claude Code из settings с окружением env (nil — окружение процесса), примет ли он каждую
// модель и усилие из models под текущим входом. Ответы возвращаются в порядке models.
//
// Все модели проверяются за один запуск CLI с пределом в минуту. CheckModels не тратит токенов, не сохраняет сессию и
// не запускает хуков. Из settings берутся только Bin и Args. Усилие проверяется, только если CLI называет усилия этой
// модели; иначе проверяется одно имя. Псевдоним вроде opus CLI принимает и с отозванным входом.
//
// Ошибка — CLI не запустился, не ответил за минуту, в нём нет входа или он не проверил хотя бы одну модель: отказал с
// кодом, отличным от not_found. При ошибке ответов нет ни по одной модели.
func CheckModels(ctx context.Context, settings drivers.Settings, env []string, models []drivers.Model) ([]drivers.ModelCheck, error) {
	requests := make([]string, 0, 1+len(models))
	requests = append(requests, initRequest)
	for i, m := range models {
		data, err := json.Marshal(setModelRequest{
			Type:      "control_request",
			RequestID: fmt.Sprintf("model-%d", i),
			Request:   setModelPayload{Subtype: "set_model", Model: m.Name},
		})
		if err != nil {
			return nil, err
		}
		requests = append(requests, string(data))
	}

	var init *initResult
	answers := make([]modelAnswer, len(models))
	seen := make([]bool, len(models))
	received := 0

	err := launch.Dialog(ctx, controlCommand(settings, env), requests, func(line []byte) ([]string, bool, error) {
		var r controlResponse
		if json.Unmarshal(line, &r) != nil || r.Type != "control_response" {
			return nil, false, nil
		}
		switch {
		case r.Response.RequestID == "init":
			if r.Response.Subtype != "success" {
				return nil, false, errors.New("claude не ответил на initialize: " + r.Response.Error)
			}
			var res initResult
			if err := json.Unmarshal(r.Response.Response, &res); err != nil {
				return nil, false, err
			}
			init = &res
		case strings.HasPrefix(r.Response.RequestID, "model-"):
			idx, err := strconv.Atoi(strings.TrimPrefix(r.Response.RequestID, "model-"))
			if err != nil || idx < 0 || idx >= len(models) || seen[idx] {
				return nil, false, nil
			}
			ans := modelAnswer{
				Subtype:   r.Response.Subtype,
				Error:     r.Response.Error,
				ErrorCode: r.Response.ErrorCode,
			}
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
			answers[idx] = ans
			seen[idx] = true
			received++
		}
		return nil, init != nil && received == len(models), nil
	})
	if err != nil {
		return nil, err
	}
	if !init.Account.signedIn() {
		return nil, errors.New("в claude нет входа")
	}
	out := make([]drivers.ModelCheck, len(models))
	for i, m := range models {
		verdict, err := check(m, init.Models, answers[i])
		if err != nil {
			return nil, err
		}
		out[i] = verdict
	}
	return out, nil
}
