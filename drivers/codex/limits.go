package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/internal/launch"
)

var appInitRequests = []string{
	`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"smith","version":"0"}}}`,
	`{"jsonrpc":"2.0","method":"initialized"}`,
}

var rateLimitsRequest = append(slices.Clone(appInitRequests),
	`{"jsonrpc":"2.0","id":2,"method":"account/rateLimits/read","params":{}}`,
)

func appServer(settings drivers.Settings, env []string) agent.Command {
	// Запускаем app-server, потому что он без промпта отдаёт лимиты подписки, вход и каталог моделей.
	args := append(slices.Clone(settings.Args), "-c", noUpdateCheck, "app-server")
	return agent.Command{Path: settings.Bin, Argv: args, Env: env, Timeout: time.Minute}
}

// appWindow — окно в ответе account/rateLimits/read: сброс в unix-секундах.
type appWindow struct {
	UsedPercent        float64 `json:"usedPercent"`
	WindowDurationMins *int64  `json:"windowDurationMins"`
	ResetsAt           *int64  `json:"resetsAt"`
}

// rateLimitsResponse — ответ JSON-RPC на account/rateLimits/read: result или error.
type rateLimitsResponse struct {
	ID    *int `json:"id"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
	Result *struct {
		RateLimits struct {
			Primary   *appWindow `json:"primary"`
			Secondary *appWindow `json:"secondary"`
			Reached   *string    `json:"rateLimitReachedType"`
		} `json:"rateLimits"`
	} `json:"result"`
}

// Limits — окна подписки, под которой вошёл codex из settings, с окружением env (nil — окружение процесса).
//
// Окна называются по длине, как в Outcome.Limits запуска: five_hour, seven_day, иначе <минуты>_minutes. Status равен
// rejected, а Reason — типу исчерпанного лимита, когда codex его называет. Limits не тратит токенов. model не влияет:
// окна общие для всей подписки.
//
// Ошибка — codex не ответил или ответил ошибкой.
func Limits(ctx context.Context, settings drivers.Settings, env []string, model string) (*agent.Limits, error) {
	line, err := launch.Request(ctx, appServer(settings, env), rateLimitsRequest, func(line []byte) bool {
		var r rateLimitsResponse
		return json.Unmarshal(line, &r) == nil && r.ID != nil && *r.ID == 2
	})
	if err != nil {
		return nil, err
	}
	var r rateLimitsResponse
	if err := json.Unmarshal(line, &r); err != nil {
		return nil, err
	}
	if r.Error != nil {
		return nil, errors.New("codex не отдал лимиты: " + r.Error.Message)
	}
	if r.Result == nil {
		return nil, errors.New("в ответе codex нет лимитов")
	}
	limits := r.Result.RateLimits
	status := "allowed"
	if limits.Reached != nil && *limits.Reached != "" {
		status = "rejected"
	}
	out := &agent.Limits{Status: &status, Reason: limits.Reached, Windows: map[string]agent.Window{}}
	for _, w := range []*appWindow{limits.Primary, limits.Secondary} {
		if w == nil {
			continue
		}
		out.Windows[windowName(w.WindowDurationMins)] = agent.Window{UsedPercent: w.UsedPercent, ResetsAt: w.ResetsAt}
	}
	return out, nil
}

// windowName называет окно codex по его длине в минутах; nil — окно без длины.
func windowName(minutes *int64) string {
	if minutes == nil {
		return "window"
	}
	if known, ok := codexWindows[*minutes]; ok {
		return known
	}
	return fmt.Sprintf("%d_minutes", *minutes)
}
