package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/internal/launch"
)

type rpcResponse struct {
	ID    *int `json:"id"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
	Result *json.RawMessage `json:"result"`
}

type accountResponse struct {
	Account            *struct{} `json:"account"`
	RequiresOpenAIAuth bool      `json:"requiresOpenaiAuth"`
}

// Собственного провайдера (account null, requiresOpenaiAuth false) тоже считаем ошибкой, потому что model/list отдаёт
// для него встроенный каталог OpenAI, а не его модели.
func (r accountResponse) signedIn() error {
	if r.Account != nil {
		return nil
	}
	if !r.RequiresOpenAIAuth {
		return errors.New("у codex настроен сторонний провайдер: каталог моделей недоступен")
	}
	return errors.New("в codex нет входа")
}

type catalogModel struct {
	Model                     string `json:"model"`
	Hidden                    bool   `json:"hidden"`
	SupportedReasoningEfforts []struct {
		ReasoningEffort string `json:"reasoningEffort"`
	} `json:"supportedReasoningEfforts"`
}

type modelListPage struct {
	Data       []catalogModel `json:"data"`
	NextCursor *string        `json:"nextCursor"`
}

type modelListRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Method  string          `json:"method"`
	Params  modelListParams `json:"params"`
}

type modelListParams struct {
	IncludeHidden bool   `json:"includeHidden"`
	Cursor        string `json:"cursor,omitempty"`
}

func modelListCall(id int, cursor string) (string, error) {
	data, err := json.Marshal(modelListRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  "model/list",
		Params:  modelListParams{IncludeHidden: true, Cursor: cursor},
	})
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func check(m drivers.Model, catalog []catalogModel) drivers.ModelCheck {
	for _, entry := range catalog {
		if entry.Model != m.Name {
			continue
		}
		if m.Effort == "" {
			return drivers.ModelCheck{}
		}
		var efforts []string
		for _, e := range entry.SupportedReasoningEfforts {
			if e.ReasoningEffort == m.Effort {
				return drivers.ModelCheck{}
			}
			efforts = append(efforts, e.ReasoningEffort)
		}
		return drivers.ModelCheck{Refused: drivers.RefusedEffort, Offered: efforts}
	}
	var offered []string
	for _, entry := range catalog {
		if !entry.Hidden {
			offered = append(offered, entry.Model)
		}
	}
	return drivers.ModelCheck{Refused: drivers.RefusedModel, Offered: offered}
}

// CheckModels спрашивает у codex из settings с окружением env (nil — окружение процесса), примет ли он каждую модель и
// усилие из models под текущим входом. Ответы возвращаются в порядке models.
//
// Все модели проверяются за один запуск app-server с пределом в минуту. CheckModels не тратит токенов. Из settings
// берутся только Bin и Args. Скрытые модели каталога принимаются, но в Offered не попадают.
//
// Ошибка — codex не запустился, не ответил за минуту, ответил ошибкой, в нём нет входа или настроен собственный
// провайдер. Вход только по CODEX_API_KEY из окружения — тоже ошибка, хотя запуск с ним работает: app-server не видит
// этого ключа. При ошибке ответов нет ни по одной модели.
func CheckModels(ctx context.Context, settings drivers.Settings, env []string, models []drivers.Model) ([]drivers.ModelCheck, error) {
	firstPage, err := modelListCall(3, "")
	if err != nil {
		return nil, err
	}
	requests := append(slices.Clone(appInitRequests),
		`{"jsonrpc":"2.0","id":2,"method":"account/read","params":{}}`,
		firstPage,
	)

	var (
		account     accountResponse
		gotAccount  bool
		catalog     []catalogModel
		catalogDone bool
		pageID      = 3
	)

	err = launch.Dialog(ctx, appServer(settings, env), requests, func(line []byte) ([]string, bool, error) {
		var r rpcResponse
		if json.Unmarshal(line, &r) != nil || r.ID == nil {
			return nil, false, nil
		}
		switch *r.ID {
		case 1:
			if r.Error != nil {
				return nil, false, errors.New("codex не ответил на initialize: " + r.Error.Message)
			}
		case 2:
			if r.Error != nil {
				return nil, false, errors.New("codex не проверил вход: " + r.Error.Message)
			}
			if r.Result == nil {
				return nil, false, errors.New("в ответе codex нет данных входа")
			}
			if err := json.Unmarshal(*r.Result, &account); err != nil {
				return nil, false, err
			}
			gotAccount = true
		case pageID:
			if catalogDone {
				return nil, false, nil
			}
			if r.Error != nil {
				return nil, false, fmt.Errorf("codex не отдал список моделей: %s", r.Error.Message)
			}
			if r.Result == nil {
				return nil, false, errors.New("в ответе codex нет списка моделей")
			}
			var page modelListPage
			if err := json.Unmarshal(*r.Result, &page); err != nil {
				return nil, false, err
			}
			catalog = append(catalog, page.Data...)
			if page.NextCursor != nil && *page.NextCursor != "" {
				pageID++
				next, err := modelListCall(pageID, *page.NextCursor)
				if err != nil {
					return nil, false, err
				}
				return []string{next}, false, nil
			}
			catalogDone = true
		}
		return nil, gotAccount && catalogDone, nil
	})
	if err != nil {
		return nil, err
	}
	if err := account.signedIn(); err != nil {
		return nil, err
	}
	out := make([]drivers.ModelCheck, len(models))
	for i, m := range models {
		out[i] = check(m, catalog)
	}
	return out, nil
}
