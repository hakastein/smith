package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/internal/launch"
)

var rateLimitsRequest = []string{
	`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"smith","version":"0"}}}`,
	`{"jsonrpc":"2.0","method":"initialized"}`,
	`{"jsonrpc":"2.0","id":2,"method":"account/rateLimits/read","params":{}}`,
}

type appWindow struct {
	UsedPercent        float64 `json:"usedPercent"`
	WindowDurationMins *int64  `json:"windowDurationMins"`
	ResetsAt           *int64  `json:"resetsAt"`
}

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

// Limits — окна подписки входа codex в env по account/rateLimits/read у app-server. model не влияет: окна у
// подписки общие.
func Limits(ctx context.Context, settings drivers.Settings, env []string, model string) (*agent.Limits, error) {
	args := append(slices.Clone(settings.Args), "-c", noUpdateCheck, "app-server")
	line, err := launch.Ask(ctx, settings.Bin, args, env, rateLimitsRequest, func(line []byte) bool {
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

func windowName(minutes *int64) string {
	if minutes == nil {
		return "window"
	}
	if known, ok := codexWindows[*minutes]; ok {
		return known
	}
	return fmt.Sprintf("%d_minutes", *minutes)
}
