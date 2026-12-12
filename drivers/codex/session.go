package codex

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/internal/journal"
	"github.com/hakastein/smith/prices"
)

// SessionEnv — переменная окружения с id сессии у команд агента.
const SessionEnv = "CODEX_THREAD_ID"

// Session читает rollout-файл сессии Codex с байта from и оценивает ходы по catalog. Возвращает события и смещение
// для следующего чтения.
func Session(path string, from int64, catalog prices.Catalog) ([]*agent.Event, int64, error) {
	lines, next, err := journal.Lines(path, 0)
	if err != nil {
		return nil, from, err
	}
	var out []*agent.Event
	var thread, model string
	var offset int64
	for _, line := range lines {
		start := offset
		offset += int64(len(line)) + 1
		mine := start >= from
		// Модель хода задаёт последний turn_context до него, даже если тот раньше from.
		if !mine && !bytes.Contains(line, []byte(`"turn_context"`)) && !bytes.Contains(line, []byte(`"session_meta"`)) {
			continue
		}
		var r sessionRecord
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		switch {
		case r.Type == "session_meta":
			thread = r.Payload.ID
		case r.Type == "turn_context" && r.Payload.Model != "":
			model = r.Payload.Model
		}
		if !mine {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, r.Timestamp)
		e := &agent.Event{Raw: line, Time: at, Kind: r.Type}
		switch item := r.Payload.Item; {
		case r.Type == "session_meta":
			e.Session = &agent.Session{ID: thread, Model: model}
		case item.Type == "UserMessage":
			var parts []string
			for _, c := range item.Content {
				parts = append(parts, c.Text)
			}
			e.Prompt = strings.Join(parts, "\n")
		case item.Type == "SubAgentActivity" && item.AgentThreadID != "":
			e.Subagent = rollout(path, item.AgentThreadID)
		// Ходы субагентов — в их собственных rollout-файлах.
		case r.Type == "token_usage_record" && (r.Payload.ThreadID == "" || r.Payload.ThreadID == thread):
			var u codexUsage
			if json.Unmarshal(r.Payload.Usage, &u) != nil {
				continue
			}
			usage := u.usage()
			e.Turn = &agent.Turn{MessageID: r.Payload.Response, Model: model, Usage: &usage}
			e.Turn.Cost = catalog.Cost(model, usage)
		}
		out = append(out, e)
	}
	return out, max(next, from), nil
}

func rollout(path, thread string) string {
	sessions := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(path))))
	found, _ := filepath.Glob(filepath.Join(sessions, "*", "*", "*", "rollout-*-"+thread+".jsonl"))
	if len(found) == 0 {
		return ""
	}
	return found[0]
}
