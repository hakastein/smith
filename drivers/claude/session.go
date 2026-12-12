package claude

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/internal/journal"
	"github.com/hakastein/smith/prices"
)

// SessionEnv — переменная окружения с id сессии у команд агента.
const SessionEnv = "CLAUDE_CODE_SESSION_ID"

// Модель записей, которые Claude Code пишет без запроса к API.
const synthetic = "<synthetic>"

type transcript struct {
	Type          string    `json:"type"`
	Timestamp     time.Time `json:"timestamp"`
	SessionID     string    `json:"sessionId"`
	IsMeta        bool      `json:"isMeta"`
	IsCompact     bool      `json:"isCompactSummary"`
	ToolUseResult *struct {
		AgentID string `json:"agentId"`
	} `json:"toolUseResult"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// Session читает транскрипт сессии Claude Code с байта from и оценивает ходы по catalog. Возвращает события и
// смещение для следующего чтения.
func Session(path string, from int64, catalog prices.Catalog) ([]*agent.Event, int64, error) {
	lines, next, err := journal.Lines(path, from)
	if err != nil {
		return nil, from, err
	}
	var out []*agent.Event
	for _, line := range lines {
		var t transcript
		if json.Unmarshal(line, &t) != nil {
			continue
		}
		// parse не разбирает промпт со строковым content.
		events, err := parse(line, catalog)
		if err != nil {
			events = []*agent.Event{{Raw: line, Time: t.Timestamp, Kind: t.Type}}
		}
		for _, e := range events {
			if e.Turn != nil && e.Turn.Model == synthetic {
				e.Turn = nil
			}
			if e.Kind == "user" && !t.IsMeta && !t.IsCompact {
				e.Prompt = promptText(t.Message.Content)
			}
			if t.ToolUseResult != nil && t.ToolUseResult.AgentID != "" {
				e.Subagent = subagentJournal(path, t.SessionID, t.ToolUseResult.AgentID)
			}
			out = append(out, e)
		}
	}
	return out, next, nil
}

func subagentJournal(path, session, agent string) string {
	dir := filepath.Dir(path)
	if filepath.Base(dir) != "subagents" {
		dir = filepath.Join(dir, session, "subagents")
	}
	return filepath.Join(dir, "agent-"+agent+".jsonl")
}

func promptText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var blocks []block
	if json.Unmarshal(content, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "tool_result" {
			return ""
		}
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}
