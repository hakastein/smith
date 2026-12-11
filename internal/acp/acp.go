package acp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/internal/launch"
)

type Options struct {
	Cwd      string
	Model    string
	Effort   string
	Thinking bool
	Prompt   string
	// SystemPrompt — текст, который дописывается к системному промпту агента; пусто — не дописывается.
	SystemPrompt string
	// Schema — файл JSON Schema итогового ответа; пусто — ответ свободным текстом.
	Schema string
	Allow  []string
	// Meta — _meta запроса session/new.
	Meta map[string]any
	// Command — текст команды из rawInput вызова вида execute; nil — ключи command, cmd и CommandLine.
	Command func(raw json.RawMessage) string
	// Status — код ответа API по тексту ошибки агента; nil — не распознаётся.
	Status func(text string) *int
	// Spawn — инструмент, которым агент запускает субагента; Child — субагент, чей это вызов, по его ID; "" —
	// вызов самого агента. Субагент привязывается к самому раннему вызову Spawn без субагента.
	Spawn string
	Child func(callID string) string
}

// schemaAttempts — сколько раз агент отвечает на задание со схемой, прежде чем запуск сорвётся.
const schemaAttempts = 3

// exitGrace — сколько агент завершается после конца stdin, прежде чем группу его процессов убьют.
const exitGrace = 30 * time.Second

func Run(ctx context.Context, cmd agent.Command, t *agent.Telemetry, o Options) *agent.Outcome {
	ctx, kill := context.WithCancel(ctx)
	defer kill()
	toAgent, stdin := io.Pipe()
	cmd.Stdin = toAgent
	p := agent.Start(ctx, cmd, t)
	stdout, fromAgent := io.Pipe()
	read := make(chan struct{})
	go func() {
		defer close(read)
		for line := range p.Lines() {
			fromAgent.Write(append(line, '\n'))
		}
		fromAgent.Close()
	}()
	c := &client{o: o, tally: launch.NewTally(t)}
	conn := acp.NewClientSideConnection(c, stdin, stdout)
	conn.SetLogger(t.Logger())
	talk := ctx
	if cmd.Timeout > 0 {
		var cancel context.CancelFunc
		talk, cancel = context.WithTimeout(ctx, cmd.Timeout)
		defer cancel()
	}
	if r := c.converse(talk, conn); r != nil {
		c.add(&agent.Event{Kind: "result", Result: r, Failed: r.IsError})
	}
	stdin.Close()
	// Поток агента дочитывается и после разговора: без читателя процесс встанет на записи в stdout.
	stdout.Close()
	select {
	case <-read:
	case <-time.After(exitGrace):
		kill()
		<-read
	}
	out := c.tally.Outcome(p.Wait(), o.Model, o.Effort)
	out.ContextTokens = max(out.ContextTokens, c.context)
	return out
}

type client struct {
	o     Options
	mu    sync.Mutex
	tally *launch.Tally
	// Текущее сообщение агента: куски текста и размышлений копятся до смены messageId или вызова инструмента.
	message  string
	text     strings.Builder
	thinking strings.Builder
	started  bool
	answer   string
	context  int64
	cost     *float64
	spawns   []string
	parents  map[string]string
}

func (c *client) add(e *agent.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.tally.Add(e)
}

func (c *client) converse(ctx context.Context, conn *acp.ClientSideConnection) *agent.Result {
	if _, err := conn.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber,
		ClientInfo: &acp.Implementation{Name: "smith"}}); err != nil {
		return c.failure("initialize", err)
	}
	request := acp.NewSessionRequest{Cwd: c.o.Cwd, McpServers: []acp.McpServer{}}
	if c.o.SystemPrompt != "" {
		request.SystemPrompt = &acp.SystemPrompt{Mode: acp.SystemPromptModeAppend, Content: []acp.ContentBlock{acp.TextBlock(c.o.SystemPrompt)}}
	}
	if c.o.Meta != nil {
		meta, err := acp.NewMeta(c.o.Meta)
		if err != nil {
			return c.failure("session/new", err)
		}
		request.Meta = meta
	}
	session, err := conn.NewSession(ctx, request)
	if err != nil {
		return c.failure("session/new", err)
	}
	c.add(&agent.Event{Kind: "session", Session: &agent.Session{ID: string(session.SessionId), Model: c.o.Model}})
	if err := configure(ctx, conn, session, c.o.Model, c.o.Effort); err != nil {
		return c.failure("session/set_config_option", err)
	}
	var schema *validator
	prompt := c.o.Prompt
	if c.o.Schema != "" {
		if schema, err = compile(c.o.Schema); err != nil {
			return c.failure("schema", err)
		}
		prompt += "\n\nИтоговый ответ — только JSON без пояснений и разметки по этой JSON Schema:\n" + schema.text
	}
	var usage agent.Usage
	nudged := false
	for attempt := 1; ; {
		c.startPrompt()
		response, err := conn.Prompt(ctx, acp.PromptRequest{SessionId: session.SessionId, Prompt: []acp.ContentBlock{acp.TextBlock(prompt)}})
		c.flush()
		if err != nil {
			return c.failure("session/prompt", err)
		}
		if u := response.Usage; u != nil {
			usage.InputTokens += u.InputTokens
			usage.OutputTokens += u.OutputTokens
			usage.CacheReadInputTokens += deref(u.CachedReadTokens)
			usage.CacheCreationInputTokens += deref(u.CachedWriteTokens)
			usage.ReasoningOutputTokens += deref(u.ThoughtTokens)
		}
		answer, cost := c.reply()
		r := &agent.Result{Text: answer, Cost: cost, Usage: map[string]agent.Usage{c.o.Model: usage}}
		if response.StopReason != acp.StopReasonEndTurn {
			r.IsError, r.Text = true, "агент остановился: "+string(response.StopReason)
			return r
		}
		// Агенты заканчивают ход без ответа и после отклонённого запроса прав.
		if answer == "" && !nudged {
			nudged = true
			prompt = "Ход закончился без итогового ответа. Продолжи задание без отклонённых действий и дай итоговый ответ."
			continue
		}
		if schema == nil {
			return r
		}
		checked, problem := schema.check(answer)
		if problem == nil {
			r.Text = checked
			return r
		}
		if attempt == schemaAttempts {
			r.IsError, r.Text = true, "ответ не прошёл проверку JSON Schema: "+problem.Error()
			return r
		}
		attempt++
		prompt = "Итоговый ответ не прошёл проверку JSON Schema: " + problem.Error() + "\nПришли итоговый ответ заново — только JSON."
	}
}

func (c *client) failure(step string, err error) *agent.Result {
	text := step + ": " + err.Error()
	var re *acp.RequestError
	if errors.As(err, &re) {
		text = step + ": " + re.Message
		if len(re.Data) > 0 {
			text += " " + string(re.Data)
		}
	}
	_, cost := c.reply()
	r := &agent.Result{Text: text, IsError: true, Cost: cost}
	if c.o.Status != nil {
		r.APIStatus = c.o.Status(text)
	}
	return r
}

func deref(v *int64) int64 {
	if v == nil {
		return 0
	}
	return *v
}

// Модель вида «база-уровень», которой нет среди моделей, уходит агенту базой и уровнем размышлений, если effort
// не задан.
func configure(ctx context.Context, conn *acp.ClientSideConnection, s acp.NewSessionResponse, model, effort string) error {
	options := s.ConfigOptions
	set := func(category acp.SessionConfigOptionCategory, value string) error {
		option := find(options, category)
		if option == nil {
			return fmt.Errorf("у агента нет параметра %s", category)
		}
		values := choices(option)
		if !slices.Contains(values, value) {
			return fmt.Errorf("%s %q агенту неизвестно; есть %s", category, value, strings.Join(values, ", "))
		}
		response, err := conn.SetSessionConfigOption(ctx, acp.SetSessionConfigOptionRequest{ValueId: &acp.SetSessionConfigOptionValueId{
			SessionId: s.SessionId, ConfigId: option.Id, Value: acp.SessionConfigValueId(value)}})
		if err == nil && response.ConfigOptions != nil {
			options = response.ConfigOptions
		}
		return err
	}
	if model != "" {
		if option := find(options, acp.SessionConfigOptionCategoryModel); option != nil && !slices.Contains(choices(option), model) {
			if levels := find(options, acp.SessionConfigOptionCategoryThoughtLevel); levels != nil {
				for _, level := range choices(levels) {
					if base, ok := strings.CutSuffix(model, "-"+level); ok && slices.Contains(choices(option), base) {
						model, effort = base, cmp.Or(effort, level)
						break
					}
				}
			}
		}
		if err := set(acp.SessionConfigOptionCategoryModel, model); err != nil {
			return err
		}
	}
	if effort != "" {
		return set(acp.SessionConfigOptionCategoryThoughtLevel, effort)
	}
	return nil
}

func find(options []acp.SessionConfigOption, category acp.SessionConfigOptionCategory) *acp.SessionConfigOptionSelect {
	for _, o := range options {
		if o.Select != nil && o.Select.Category != nil && *o.Select.Category == category {
			return o.Select
		}
	}
	return nil
}

func choices(o *acp.SessionConfigOptionSelect) []string {
	var out []string
	if u := o.Options.Ungrouped; u != nil {
		for _, v := range *u {
			out = append(out, string(v.Value))
		}
	}
	if g := o.Options.Grouped; g != nil {
		for _, group := range *g {
			for _, v := range group.Options {
				out = append(out, string(v.Value))
			}
		}
	}
	return out
}
