package antigravity

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers/antigravity/internal/modellist"
	"github.com/hakastein/smith/internal/journal"
	"github.com/hakastein/smith/prices"
)

// SessionEnv — переменная окружения с id сессии у команд агента.
const SessionEnv = "ANTIGRAVITY_CONVERSATION_ID"

// Unrecorded — поля agent.Usage, которых нет в журнале agy.
var Unrecorded = []string{"cacheCreationInputTokens", "cacheCreation1hInputTokens", "reasoningOutputTokens"}

type step struct {
	Index     int       `json:"step_index"`
	Source    string    `json:"source"`
	Type      string    `json:"type"`
	CreatedAt time.Time `json:"created_at"`
	Content   string    `json:"content"`
	Truncated []string  `json:"truncated_fields"`
	Model     string    `json:"model"`
	Input     *int64    `json:"input_tokens"`
	CacheRead int64     `json:"cache_read_tokens"`
	Output    int64     `json:"output_tokens"`
}

// Запуск субагента записан текстом шага.
var subagent = regexp.MustCompile(`Created the following subagent:[\s\S]*?"conversationId":\s*"([^"]+)"`)

// Session читает transcript.jsonl разговора agy с байта from и оценивает ходы по catalog. Возвращает события и
// смещение для следующего чтения.
func Session(path string, from int64, catalog prices.Catalog) ([]*agent.Event, int64, error) {
	lines, next, err := journal.Lines(path, from)
	if err != nil {
		return nil, from, err
	}
	logs := filepath.Dir(path)
	brain := filepath.Dir(filepath.Dir(filepath.Dir(logs)))
	var out []*agent.Event
	for _, line := range lines {
		var s step
		if json.Unmarshal(line, &s) != nil {
			continue
		}
		e := &agent.Event{Raw: line, Time: s.CreatedAt, Kind: s.Type}
		switch {
		case s.Type == "USER_INPUT" && s.Source == "USER_EXPLICIT":
			e.Prompt = s.Content
			// Урезанный промпт целиком лежит в transcript_full.jsonl.
			if slices.Contains(s.Truncated, "content") {
				e.Prompt = fullContent(filepath.Join(logs, "transcript_full.jsonl"), s.Index, s.Content)
			}
		case s.Type == "PLANNER_RESPONSE" && s.Input != nil:
			usage := agent.Usage{InputTokens: *s.Input, CacheReadInputTokens: s.CacheRead, OutputTokens: s.Output}
			e.Turn = &agent.Turn{MessageID: strconv.Itoa(s.Index), Model: s.Model, Usage: &usage}
			e.Turn.Cost = catalog.Cost(modellist.Base(s.Model), usage)
		default:
			if m := subagent.FindStringSubmatch(s.Content); m != nil {
				e.Subagent = filepath.Join(brain, m[1], ".system_generated", "logs", "transcript.jsonl")
			}
		}
		out = append(out, e)
	}
	return out, next, nil
}

func fullContent(path string, index int, truncated string) string {
	lines, _, err := journal.Lines(path, 0)
	if err != nil {
		return truncated
	}
	for _, line := range lines {
		var s step
		if json.Unmarshal(line, &s) == nil && s.Index == index && s.Type == "USER_INPUT" {
			return s.Content
		}
	}
	return truncated
}
