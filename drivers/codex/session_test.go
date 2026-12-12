package codex_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers/codex"
)

func turnsOf(events []*agent.Event) []*agent.Turn {
	var out []*agent.Turn
	for _, e := range events {
		if e.Turn != nil {
			out = append(out, e.Turn)
		}
	}
	return out
}

func TestSession(t *testing.T) {
	sessions := filepath.Join(t.TempDir(), "sessions")
	path := filepath.Join(sessions, "2026", "12", "01", "rollout-2026-12-01T10-00-00-t1.jsonl")
	child := filepath.Join(sessions, "2026", "12", "02", "rollout-2026-12-02T00-00-00-t2.jsonl")
	for _, p := range []string{path, child} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(child, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	first := `{"timestamp":"2026-12-01T10:00:00Z","type":"session_meta","payload":{"id":"t1","session_id":"t1"}}
{"timestamp":"2026-12-01T10:00:01Z","type":"turn_context","payload":{"model":"model-a"}}
{"timestamp":"2026-12-01T10:00:02Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"Follow the brief"}]}}}
{"timestamp":"2026-12-01T10:00:03Z","type":"token_usage_record","payload":{"thread_id":"t1","response_id":"r1","usage":{"input_tokens":100,"cached_input_tokens":60,"cache_write_input_tokens":10,"output_tokens":5}}}
{"timestamp":"2026-12-01T10:00:04Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"SubAgentActivity","agent_thread_id":"t2"}}}
{"timestamp":"2026-12-01T10:00:05Z","type":"token_usage_record","payload":{"thread_id":"t2","response_id":"r9","usage":{"input_tokens":1,"output_tokens":1}}}
{"timestamp":"2026-12-01T10:00:06Z","type":"turn_context","payload":{"model":"model-b"}}
`
	second := `{"timestamp":"2026-12-01T10:00:07Z","type":"token_usage_record","payload":{"thread_id":"t1","response_id":"r2","usage":{"input_tokens":10,"output_tokens":1}}}
`
	if err := os.WriteFile(path, []byte(first), 0o644); err != nil {
		t.Fatal(err)
	}

	events, next, err := codex.Session(path, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next != int64(len(first)) || events[0].Session == nil || events[0].Session.ID != "t1" {
		t.Errorf("next %d, первое событие %+v", next, events[0])
	}
	var prompt, subagent string
	for _, e := range events {
		prompt += e.Prompt
		subagent += e.Subagent
	}
	if prompt != "Follow the brief" || subagent != child {
		t.Errorf("промпт %q, субагент %q", prompt, subagent)
	}
	turns := turnsOf(events)
	if len(turns) != 1 {
		t.Fatalf("ходы %+v: запрос субагента — в журнале субагента", turns)
	}
	if u := turns[0].Usage; turns[0].MessageID != "r1" || turns[0].Model != "model-a" || u.InputTokens != 30 ||
		u.CacheReadInputTokens != 60 || u.CacheCreationInputTokens != 10 {
		t.Errorf("ход %+v, usage %+v", turns[0], u)
	}

	if err := os.WriteFile(path, []byte(first+second), 0o644); err != nil {
		t.Fatal(err)
	}
	more, _, err := codex.Session(path, next, nil)
	if err != nil {
		t.Fatal(err)
	}
	if turns := turnsOf(more); len(turns) != 1 || turns[0].Model != "model-b" {
		t.Errorf("дочитано %+v: модель хода — из turn_context до прочитанного", turns)
	}
}
