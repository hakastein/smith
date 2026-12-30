// Package appserver составляет запросы к `codex app-server` и разбирает его ответы. Процесс запускает пакет codex.
package appserver

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/hakastein/smith/drivers"
)

// Handshake возвращает сообщения, с которых начинается любой обмен с app-server. Следующим запросам нужен id от 2,
// потому что id 1 занимает initialize.
func Handshake() []string {
	return []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"smith","version":"0"}}}`,
		`{"jsonrpc":"2.0","method":"initialized"}`,
	}
}

const firstPageID = 3

// ModelDialog — один обмен с app-server о моделях. app-server называет свой вход и отдаёт каталог моделей по страницам,
// а ModelDialog сверяет с каталогом спрошенные модели.
type ModelDialog struct {
	asked       []drivers.Model
	account     *accountResponse
	catalog     []catalogModel
	pageID      int
	catalogDone bool
	checks      []drivers.ModelCheck
}

// NewModelDialog начинает обмен о моделях asked. Для каждого запуска app-server нужен свой обмен.
func NewModelDialog(asked []drivers.Model) *ModelDialog {
	return &ModelDialog{asked: asked, pageID: firstPageID}
}

// Requests возвращает сообщения, которые app-server получает сразу после запуска. Следующие страницы каталога
// запрашивает Reply.
func (d *ModelDialog) Requests() []string {
	return append(Handshake(),
		`{"jsonrpc":"2.0","id":2,"method":"account/read","params":{}}`,
		modelListCall(firstPageID, ""),
	)
}

// Reply разбирает строку stdout app-server. more — запрос следующей страницы каталога. done — app-server назвал вход и
// отдал весь каталог, поэтому Checks готов. Строки, которые не отвечают на запросы обмена, Reply пропускает.
//
// Ошибка — app-server ответил ошибкой или без нужных данных, в нём нет входа или настроен собственный провайдер.
func (d *ModelDialog) Reply(line []byte) (more []string, done bool, err error) {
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
		var account accountResponse
		if err := json.Unmarshal(*r.Result, &account); err != nil {
			return nil, false, err
		}
		d.account = &account
	case d.pageID:
		if d.catalogDone {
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
		d.catalog = append(d.catalog, page.Data...)
		if page.NextCursor != nil && *page.NextCursor != "" {
			d.pageID++
			return []string{modelListCall(d.pageID, *page.NextCursor)}, false, nil
		}
		d.catalogDone = true
	}
	if d.account == nil || !d.catalogDone {
		return nil, false, nil
	}
	if err := d.account.signedIn(); err != nil {
		return nil, false, err
	}
	d.checks = make([]drivers.ModelCheck, len(d.asked))
	for i, m := range d.asked {
		d.checks[i] = check(m, d.catalog)
	}
	return nil, true, nil
}

// Checks возвращает ответы о моделях в том порядке, в котором их получил NewModelDialog, и nil, пока Reply не вернул
// done.
func (d *ModelDialog) Checks() []drivers.ModelCheck { return d.checks }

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

func modelListCall(id int, cursor string) string {
	data, _ := json.Marshal(modelListRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  "model/list",
		Params:  modelListParams{IncludeHidden: true, Cursor: cursor},
	})
	return string(data)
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
