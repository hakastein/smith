package claude

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"time"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/internal/launch"
)

const initRequest = `{"type":"control_request","request_id":"init","request":{"subtype":"initialize"}}`

var usageRequest = []string{
	initRequest,
	`{"type":"control_request","request_id":"usage","request":{"subtype":"get_usage","skip_behaviors":true}}`,
}

func controlCommand(settings drivers.Settings, env []string) agent.Command {
	if env == nil {
		env = os.Environ()
	}
	// Без промпта CLI отвечает только на control-запросы.
	args := append(slices.Clone(settings.Args), "-p", "--input-format", "stream-json", "--output-format", "stream-json",
		"--verbose", "--no-session-persistence", "--settings", `{"disableAllHooks":true}`)
	return agent.Command{Path: settings.Bin, Argv: args, Env: append(slices.Clone(env), "DISABLE_AUTOUPDATER=1"),
		Timeout: time.Minute}
}

// usageWindow — окно в rate_limits ответа get_usage: использование в процентах, сброс в RFC 3339.
type usageWindow struct {
	Utilization        *float64 `json:"utilization"`
	UtilizationPrecise *float64 `json:"utilization_precise"`
	ResetsAt           string   `json:"resets_at"`
}

// usageResponse — control_response на get_usage. Окна без utilization (null) в ответе есть, но не действуют.
type usageResponse struct {
	Type     string `json:"type"`
	Response struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
		Error     string `json:"error"`
		Response  struct {
			Available bool                       `json:"rate_limits_available"`
			Limits    map[string]json.RawMessage `json:"rate_limits"`
		} `json:"response"`
	} `json:"response"`
}

// Limits — окна подписки, под которой вошёл Claude Code из settings, с окружением env (nil — окружение процесса).
//
// Окна называются five_hour, seven_day и по именам недельных окон отдельных моделей, вроде seven_day_opus. Status
// равен rejected, когда хоть одно окно израсходовано. Limits не тратит токенов, не сохраняет сессию и не запускает
// хуков. model не влияет: окна общие для всей подписки.
//
// Ошибка — CLI не ответил, вошёл не по подписке или не назвал ни одного окна.
func Limits(ctx context.Context, settings drivers.Settings, env []string, model string) (*agent.Limits, error) {
	line, err := launch.Request(ctx, controlCommand(settings, env), usageRequest,
		func(line []byte) bool {
			var r usageResponse
			return json.Unmarshal(line, &r) == nil && r.Type == "control_response" && r.Response.RequestID == "usage"
		})
	if err != nil {
		return nil, err
	}
	var r usageResponse
	if err := json.Unmarshal(line, &r); err != nil {
		return nil, err
	}
	if r.Response.Subtype != "success" {
		return nil, errors.New("claude не отдал лимиты: " + r.Response.Error)
	}
	if !r.Response.Response.Available {
		return nil, errors.New("у входа claude нет лимитов подписки")
	}
	status := "allowed"
	out := &agent.Limits{Status: &status, Windows: map[string]agent.Window{}}
	for name, raw := range r.Response.Response.Limits {
		var w usageWindow
		if json.Unmarshal(raw, &w) != nil || w.Utilization == nil {
			continue
		}
		window := agent.Window{UsedPercent: *w.Utilization}
		if w.UtilizationPrecise != nil {
			window.UsedPercent = *w.UtilizationPrecise
		}
		if at, err := time.Parse(time.RFC3339Nano, w.ResetsAt); err == nil {
			unix := at.Unix()
			window.ResetsAt = &unix
		}
		if window.UsedPercent >= 100 {
			status = "rejected"
		}
		out.Windows[name] = window
	}
	if len(out.Windows) == 0 {
		return nil, errors.New("в ответе claude нет окон лимитов")
	}
	return out, nil
}
