package acp

import (
	"cmp"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	acp "github.com/coder/acp-go-sdk"

	"github.com/hakastein/smith/agent"
)

func (c *client) SessionUpdate(_ context.Context, n acp.SessionNotification) error {
	raw, _ := json.Marshal(n)
	u := n.Update
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case u.AgentMessageChunk != nil:
		c.chunk(raw, u.AgentMessageChunk.MessageId, &c.text, u.AgentMessageChunk.Content)
	case u.AgentThoughtChunk != nil:
		if c.o.Thinking {
			c.chunk(raw, u.AgentThoughtChunk.MessageId, &c.thinking, u.AgentThoughtChunk.Content)
		}
	case u.ToolCall != nil:
		c.flushLocked()
		tc := u.ToolCall
		name := tc.Title
		if tc.Name != nil {
			name = *tc.Name
		}
		parent := c.parent(string(tc.ToolCallId))
		if name == c.o.Spawn && c.o.Spawn != "" {
			c.spawns = append(c.spawns, string(tc.ToolCallId))
		}
		c.tally.Add(&agent.Event{Raw: raw, Kind: "tool_call", Parent: parent, Turn: &agent.Turn{
			Blocks: []agent.Block{{Call: c.call(string(tc.ToolCallId), name, tc.Kind, tc.RawInput, tc.Locations)}}}})
	case u.ToolCallUpdate != nil:
		tc := u.ToolCallUpdate
		status, _ := tc.Status.Value()
		if status != acp.ToolCallStatusCompleted && status != acp.ToolCallStatusFailed {
			return nil
		}
		content, _ := tc.Content.Value()
		output, _ := tc.RawOutput.Value()
		failed := status == acp.ToolCallStatusFailed
		c.tally.Add(&agent.Event{Raw: raw, Kind: "tool_call_update", Failed: failed, Parent: c.parent(string(tc.ToolCallId)),
			Replies: []agent.Reply{{CallID: string(tc.ToolCallId), Text: replyText(content, output), IsError: failed}}})
	case u.UsageUpdate != nil:
		c.context = u.UsageUpdate.Used
		if cost := u.UsageUpdate.Cost; cost != nil && cost.Currency == "USD" {
			c.cost = &cost.Amount
		}
	}
	return nil
}

func (c *client) chunk(raw []byte, id *acp.MessageId, to *strings.Builder, content acp.ContentBlock) {
	message := ""
	if id != nil {
		message = string(*id)
	}
	if message != c.message {
		c.flushLocked()
		c.message = message
	}
	if !c.started {
		c.started = true
		c.tally.Add(&agent.Event{Raw: raw, Kind: "message_start", Start: true})
	}
	if content.Text != nil {
		to.WriteString(content.Text.Text)
	}
}

func (c *client) parent(callID string) string {
	if c.o.Child == nil {
		return ""
	}
	child := c.o.Child(callID)
	if child == "" {
		return ""
	}
	if c.parents == nil {
		c.parents = map[string]string{}
	}
	if _, ok := c.parents[child]; !ok {
		c.parents[child] = child
		if len(c.spawns) > 0 {
			c.parents[child], c.spawns = c.spawns[0], c.spawns[1:]
		}
	}
	return c.parents[child]
}

func (c *client) flush() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flushLocked()
}

func (c *client) flushLocked() {
	thinking, text := c.thinking.String(), c.text.String()
	c.thinking.Reset()
	c.text.Reset()
	c.started = false
	if thinking == "" && text == "" {
		return
	}
	var blocks []agent.Block
	if thinking != "" {
		blocks = append(blocks, agent.Block{Thinking: thinking})
	}
	if text != "" {
		blocks = append(blocks, agent.Block{Text: text})
		c.answer = text
	}
	c.tally.Add(&agent.Event{Kind: "message", Turn: &agent.Turn{MessageID: c.message, Blocks: blocks}})
}

func (c *client) reply() (string, *float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.answer, c.cost
}

func (c *client) startPrompt() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.answer = ""
}

func (c *client) call(id, name string, kind acp.ToolKind, raw json.RawMessage, locations []acp.ToolCallLocation) *agent.Call {
	call := &agent.Call{ID: id, Name: name, Input: map[string]any{}}
	if len(raw) > 0 {
		json.Unmarshal(raw, &call.Input)
	}
	switch kind {
	case acp.ToolKindExecute:
		call.Command = c.command(raw)
	case acp.ToolKindRead:
		if len(locations) > 0 {
			call.File = locations[0].Path
			if filepath.Base(call.File) == "SKILL.md" {
				call.Skill = filepath.Base(filepath.Dir(call.File))
			}
		}
	}
	return call
}

func (c *client) command(raw json.RawMessage) string {
	if c.o.Command != nil {
		return c.o.Command(raw)
	}
	var input map[string]any
	if json.Unmarshal(raw, &input) != nil {
		return ""
	}
	for _, key := range []string{"command", "cmd", "CommandLine"} {
		switch v := input[key].(type) {
		case string:
			return v
		case []any:
			var words []string
			for _, w := range v {
				if s, ok := w.(string); ok {
					words = append(words, s)
				}
			}
			return strings.Join(words, " ")
		}
	}
	return ""
}

func replyText(content []acp.ToolCallContent, output json.RawMessage) string {
	var parts []string
	for _, c := range content {
		if c.Content != nil && c.Content.Content.Text != nil {
			parts = append(parts, c.Content.Content.Text.Text)
		}
	}
	if len(parts) == 0 && len(output) > 0 {
		var s string
		if json.Unmarshal(output, &s) == nil {
			return s
		}
		return string(output)
	}
	return strings.Join(parts, "\n")
}

func (c *client) RequestPermission(_ context.Context, r acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	kind, _ := r.ToolCall.Kind.Value()
	raw, _ := r.ToolCall.RawInput.Value()
	title, _ := r.ToolCall.Title.Value()
	command := ""
	allow := false
	switch kind {
	case acp.ToolKindRead, acp.ToolKindSearch, acp.ToolKindThink:
		allow = true
	case acp.ToolKindExecute:
		command = c.command(raw)
		allow = Allowed(command, c.o.Allow)
	}
	verdict := "отклонён"
	wanted := []acp.PermissionOptionKind{acp.PermissionOptionKindRejectOnce, acp.PermissionOptionKindRejectAlways}
	if allow {
		verdict = "разрешён"
		wanted = []acp.PermissionOptionKind{acp.PermissionOptionKindAllowOnce, acp.PermissionOptionKindAllowAlways}
	}
	c.mu.Lock()
	c.tally.Add(&agent.Event{Kind: "permission", Parent: c.parent(string(r.ToolCall.ToolCallId)),
		Note: "запрос прав " + verdict + ": " + cmp.Or(command, title, string(kind))})
	c.mu.Unlock()
	for _, want := range wanted {
		for _, option := range r.Options {
			if option.Kind == want {
				return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{
					Selected: &acp.RequestPermissionOutcomeSelected{OptionId: option.OptionId, Outcome: "selected"}}}, nil
			}
		}
	}
	return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{
		Cancelled: &acp.RequestPermissionOutcomeCancelled{Outcome: "cancelled"}}}, nil
}

// Операторы оболочки отвергаются: за разрешённым началом может идти любая другая команда.
func Allowed(command string, allow []string) bool {
	if strings.ContainsAny(command, ";&|`$<>()\n") {
		return false
	}
	words := strings.Fields(command)
	for _, prefix := range allow {
		p := strings.Fields(prefix)
		if len(p) > 0 && len(p) <= len(words) && slices.Equal(words[:len(p)], p) {
			return true
		}
	}
	return false
}

func (c *client) CompleteElicitation(context.Context, acp.CompleteElicitationNotification) error {
	return nil
}

func (c *client) CreateElicitation(context.Context, acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	return acp.CreateElicitationResponse{}, acp.NewMethodNotFound("elicitation/create")
}

func (c *client) ReadTextFile(context.Context, acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, acp.NewMethodNotFound("fs/read_text_file")
}

func (c *client) WriteTextFile(context.Context, acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, acp.NewMethodNotFound("fs/write_text_file")
}

func (c *client) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, acp.NewMethodNotFound("terminal/create")
}

func (c *client) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, acp.NewMethodNotFound("terminal/kill")
}

func (c *client) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, acp.NewMethodNotFound("terminal/output")
}

func (c *client) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, acp.NewMethodNotFound("terminal/release")
}

func (c *client) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, acp.NewMethodNotFound("terminal/wait_for_exit")
}
