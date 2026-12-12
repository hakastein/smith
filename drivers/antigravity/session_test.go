package antigravity_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers/antigravity"
	"github.com/hakastein/smith/prices"
)

func TestJournal(t *testing.T) {
	brain := t.TempDir()
	logs := filepath.Join(brain, "c1", ".system_generated", "logs")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(logs, "transcript.jsonl")
	transcript := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"2026-12-01T10:00:00Z","content":"Follow the br","truncated_fields":["content"]}
{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","created_at":"2026-12-01T10:00:02Z","model":"model-a-high","input_tokens":100,"cache_read_tokens":50,"output_tokens":7}
{"step_index":2,"source":"MODEL","type":"GENERIC","created_at":"2026-12-01T10:00:03Z","content":"Created the following subagent:\n{\n  \"conversationId\":  \"c2\",\n  \"logAbsoluteUri\": \"file:///x\"\n}"}
{"step_index":3,"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"2026-12-01T10:05:00Z","content":"go on"}
`
	full := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","created_at":"2026-12-01T10:00:00Z","content":"Follow the brief at /run/brief.md"}
`
	for name, text := range map[string]string{path: transcript, filepath.Join(logs, "transcript_full.jsonl"): full} {
		if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	events, _, err := antigravity.Session(path, 0, prices.Catalog{"model-a": {Input: 1, CacheRead: 1, Output: 1}})
	if err != nil {
		t.Fatal(err)
	}
	var prompts []string
	var turns []*agent.Turn
	var subagent string
	for _, e := range events {
		if e.Prompt != "" {
			prompts = append(prompts, e.Prompt)
		}
		if e.Turn != nil {
			turns = append(turns, e.Turn)
		}
		subagent += e.Subagent
	}
	if len(prompts) != 2 || prompts[0] != "Follow the brief at /run/brief.md" {
		t.Errorf("промпты %q: урезанный промпт — из transcript_full.jsonl", prompts)
	}
	if len(turns) != 1 || turns[0].Usage.InputTokens != 100 || turns[0].Usage.CacheReadInputTokens != 50 || turns[0].Cost == nil {
		t.Errorf("ходы %+v", turns)
	}
	if want := filepath.Join(brain, "c2", ".system_generated", "logs", "transcript.jsonl"); subagent != want {
		t.Errorf("субагент %q, ждали %s", subagent, want)
	}
}
