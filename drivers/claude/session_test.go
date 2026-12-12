package claude_test

import (
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers/claude"
	"github.com/hakastein/smith/prices"
)

const transcript = `{"type":"user","sessionId":"s1","timestamp":"2026-12-01T10:00:00Z","message":{"role":"user","content":"Follow the brief at /run/brief.md"}}
{"type":"assistant","sessionId":"s1","timestamp":"2026-12-01T10:00:05Z","message":{"id":"m1","model":"model-a","content":[{"type":"thinking"}],"usage":{"input_tokens":10,"output_tokens":20,"cache_read_input_tokens":30,"cache_creation_input_tokens":40,"cache_creation":{"ephemeral_1h_input_tokens":40},"output_tokens_details":{"thinking_tokens":5}}}}
{"type":"assistant","sessionId":"s1","timestamp":"2026-12-01T10:00:06Z","message":{"id":"m1","model":"model-a","content":[{"type":"tool_use","id":"c1","name":"Agent"}],"usage":{"input_tokens":10,"output_tokens":20,"cache_read_input_tokens":30,"cache_creation_input_tokens":40,"cache_creation":{"ephemeral_1h_input_tokens":40},"output_tokens_details":{"thinking_tokens":5}}}}
{"type":"user","sessionId":"s1","timestamp":"2026-12-01T10:00:07Z","toolUseResult":{"agentId":"a7"},"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1"}]}}

{"type":"assistant","sessionId":"s1","timestamp":"2026-12-01T10:00:08Z","message":{"id":"x","model":"<synthetic>","usage":{"input_tokens":0,"output_tokens":0}}}
`

const tail = `{"type":"assistant","sessionId":"s1","timestamp":"2026-12-01T10:01:00Z","message":{"id":"m2","model":"model-b","usage":{"input_tokens":1,"output_tokens":2}}}`

func turns(events []*agent.Event) []*agent.Turn {
	var out []*agent.Turn
	for _, e := range events {
		if e.Turn != nil {
			out = append(out, e.Turn)
		}
	}
	return out
}

func TestSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	if err := os.WriteFile(path, []byte(transcript+tail), 0o644); err != nil {
		t.Fatal(err)
	}

	events, next, err := claude.Session(path, 0, prices.Catalog{"model-a": {Input: 1, Output: 1, CacheRead: 1, CacheWrite: 1, CacheWrite1h: 2}})
	if err != nil {
		t.Fatal(err)
	}
	if next != int64(len(transcript)) {
		t.Errorf("next %d: недописанная строка прочитана или целая потеряна, ждали %d", next, len(transcript))
	}
	if events[0].Prompt != "Follow the brief at /run/brief.md" || events[0].Time.IsZero() {
		t.Errorf("первое событие %+v", events[0])
	}
	got := turns(events)
	if len(got) != 2 {
		t.Fatalf("ходы %+v: сообщение из двух записей — два хода с одним MessageID, синтетическое — не ход", got)
	}
	if u := got[1].Usage; got[1].MessageID != "m1" || got[1].Model != "model-a" || u.CacheCreation1hInputTokens != 40 ||
		u.ReasoningOutputTokens != 5 || got[1].Cost == nil || math.Abs(*got[1].Cost-(10+20+30+40*2)/1e6) > 1e-12 {
		t.Errorf("ход %+v, usage %+v", got[1], u)
	}
	want := filepath.Join(filepath.Dir(path), "s1", "subagents", "agent-a7.jsonl")
	if events[3].Subagent != want || events[3].Prompt != "" {
		t.Errorf("ответ инструмента %+v: ждали журнал субагента %s и не промпт", events[3], want)
	}

	if err := os.WriteFile(path, []byte(transcript+tail+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	more, _, err := claude.Session(path, next, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := turns(more); len(got) != 1 || got[0].MessageID != "m2" || got[0].Cost != nil {
		t.Errorf("дочитано %+v: ждали ход m2 без цены", got)
	}
}
