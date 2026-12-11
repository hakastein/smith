// Package codex — драйвер Codex CLI.
package codex

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"al.essio.dev/pkg/shellescape"
	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/internal/launch"
	"github.com/pelletier/go-toml/v2"
)

// Codex CLI — бинарник `codex` из PATH, пока Settings.Bin не задал иной.
func init() {
	drivers.Register("codex", drivers.Factory{Defaults: drivers.Settings{Bin: "codex"}, Gaps: Gaps,
		New: func(s drivers.Settings, setup drivers.Setup) (drivers.Driver, error) { return New(s, setup) }})
}

var codexAuth = []string{"CODEX_API_KEY", "OPENAI_API_KEY"}

const rulesFile = "smith.rules"

// Версию бинарника задаёт окружение запуска.
const noUpdateCheck = "check_for_update_on_startup=false"

// thinkingSummary включает сводку размышлений: без неё codex exec элементов reasoning не шлёт.
const thinkingSummary = `model_reasoning_summary="detailed"`

// disabled — возможности codex, которые открывали бы агенту что-то кроме команд в песочнице, и снимок
// профиля оболочки: под /bin/sh пользователя он ломает каждую команду. Субагентов выключает agents.enabled
// (subagents): с `--disable multi_agent` codex запускает их через multi_agent v2.
var disabled = []string{"shell_snapshot", "apps", "plugins", "remote_plugin", "image_generation", "browser_use", "browser_use_external",
	"computer_use", "in_app_browser", "hooks", "tool_suggest", "skill_mcp_dependency_install", "goals"}

// subagents — может ли агент запускать субагентов.
func subagents(a drivers.Args) string { return fmt.Sprintf("agents.enabled=%t", a.Subagents) }

type price struct{ input, cached, cacheWrite, output float64 }

// Долларов за миллион токенов, Standard, запрос до 272K токенов входа:
// https://developers.openai.com/api/docs/pricing. Запрос длиннее целиком стоит
// вдвое за вход и кэш и в полтора раза за выход — там же, на страницах моделей.
// Модели без цены здесь — `$?` в отчёте.
var codexPrices = map[string]price{
	"gpt-6.1-sol":   {2, 0.1, 2.5, 10},
	"gpt-6.2-sol":   {2, 0.1, 2.5, 10},
	"gpt-6.2-astra": {8, 0.4, 10, 40},
	"gpt-6.1-terra": {1, 0.05, 1.25, 5},
}

const longPrompt = 272_000

// codexUsage — usage запроса или хода codex. В InputTokens входят прочитанные и записанные в кэш токены,
// в OutputTokens — токены рассуждения.
type codexUsage struct {
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
}

// fresh — токены входа без кэша.
func (u codexUsage) fresh() int64 {
	return u.InputTokens - u.CachedInputTokens - u.CacheWriteInputTokens
}

// requestCost — цена одного запроса по его usage; ok=false — цены модели нет.
func requestCost(model string, u codexUsage) (float64, bool) {
	p, ok := codexPrices[model]
	if !ok {
		return 0, false
	}
	input := float64(u.fresh())*p.input + float64(u.CachedInputTokens)*p.cached + float64(u.CacheWriteInputTokens)*p.cacheWrite
	output := float64(u.OutputTokens) * p.output
	if u.InputTokens > longPrompt {
		return (input*2 + output*1.5) / 1e6, true
	}
	return (input + output) / 1e6, true
}

// sessionRecord — запись журнала сессии codex: в нём то, чего нет в потоке
// `--json`, — usage запросов, лимиты и запросы субагентов.
type sessionRecord struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"` // codex пишет UTC с миллисекундами и Z: строки сравниваются как время
	Payload   struct {
		Type      string `json:"type"`
		SessionID string `json:"session_id"` // у session_meta — сессия агента, общая с его субагентами
		ThreadID  string `json:"thread_id"`  // у token_usage_record — агент или субагент запроса
		Model     string `json:"model"`      // у turn_context — модель следующих запросов
		Item      struct {
			Type          string `json:"type"`
			AgentThreadID string `json:"agent_thread_id"` // у SubAgentActivity — тред субагента
		} `json:"item"`
		Usage      json.RawMessage `json:"usage"`
		RateLimits *struct {
			Primary   *codexWindow `json:"primary"`
			Secondary *codexWindow `json:"secondary"`
			Reached   *string      `json:"rate_limit_reached_type"`
		} `json:"rate_limits"`
	} `json:"payload"`
}

type codexWindow struct {
	UsedPercent   float64 `json:"used_percent"`
	WindowMinutes *int64  `json:"window_minutes"`
	ResetsAt      *int64  `json:"resets_at"`
}

var rolloutFile = regexp.MustCompile(`rollout-[^/]*\.jsonl$`)

// sessionRecords — записи журналов запуска: агента thread и его субагентов. Журнал назван id треда, а
// запуск субагента записан в журнале родителя событием SubAgentActivity. Строка не того вида пропускается.
// shortcut: субагенты multi_agent v1 (receiver_thread_ids у CollabAgentToolCall) не находятся — искать и их,
// если codex перестанет выбирать v2.
func sessionRecords(codexHome, thread string) []sessionRecord {
	var paths []string
	// Каталога сессий нет — запуск не дошёл до запроса: записей нет.
	filepath.WalkDir(filepath.Join(codexHome, "sessions"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && rolloutFile.MatchString(path) {
			paths = append(paths, path)
		}
		return nil
	})
	var records []sessionRecord
	seen := map[string]bool{}
	for queue := []string{thread}; len(queue) > 0; queue = queue[1:] {
		id := queue[0]
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		i := slices.IndexFunc(paths, func(p string) bool { return strings.HasSuffix(p, "-"+id+".jsonl") })
		if i < 0 {
			continue
		}
		data, err := os.ReadFile(paths[i])
		if err != nil {
			continue
		}
		for _, line := range bytes.Split(data, []byte("\n")) {
			var r sessionRecord
			if json.Unmarshal(line, &r) != nil {
				continue
			}
			records = append(records, r)
			if item := r.Payload.Item; item.Type == "SubAgentActivity" {
				queue = append(queue, item.AgentThreadID)
			}
		}
	}
	return records
}

var codexWindows = map[int64]string{300: "five_hour", 10080: "seven_day"}

// sessionLimits — лимиты подписки из самой поздней записи `token_count` с `rate_limits`, в той же форме, что у
// claude: окно названо по своей длине в минутах. Журналы субагентов читаются после журнала агента целиком, поэтому
// записи упорядочены по времени.
func sessionLimits(records []sessionRecord) *agent.Limits {
	records = slices.Clone(records)
	slices.SortStableFunc(records, func(a, b sessionRecord) int { return strings.Compare(a.Timestamp, b.Timestamp) })
	for i := len(records) - 1; i >= 0; i-- {
		limits := records[i].Payload.RateLimits
		if records[i].Payload.Type != "token_count" || limits == nil {
			continue
		}
		status := "allowed"
		if limits.Reached != nil && *limits.Reached != "" {
			status = "rejected"
		}
		out := &agent.Limits{Status: &status, Reason: limits.Reached, Windows: map[string]agent.Window{}}
		for _, w := range []*codexWindow{limits.Primary, limits.Secondary} {
			if w == nil {
				continue
			}
			name := "window"
			if w.WindowMinutes != nil {
				name = fmt.Sprintf("%d_minutes", *w.WindowMinutes)
				if known, ok := codexWindows[*w.WindowMinutes]; ok {
					name = known
				}
			}
			out.Windows[name] = agent.Window{UsedPercent: w.UsedPercent, ResetsAt: w.ResetsAt}
		}
		return out
	}
	return nil
}

// sessionTotals — по запросам запуска (`token_usage_record`): usage каждого, токены по моделям, пик контекста
// агента thread и цена; цена nil, если хоть один запрос не оценить. `--json` отдаёт только сумму ходов агента
// без субагентов, а размер контекста и надбавка за длинный промпт считаются по запросам. Модель запроса —
// из turn_context его журнала.
func sessionTotals(model, thread string, records []sessionRecord) ([]json.RawMessage, map[string]agent.Usage, int64, *float64) {
	requests, usage := []json.RawMessage{}, map[string]agent.Usage{}
	var peak int64
	total, known, current := 0.0, true, model
	for _, r := range records {
		switch {
		case r.Type == "session_meta":
			current = model
		case r.Type == "turn_context" && r.Payload.Model != "":
			current = r.Payload.Model
		case r.Type == "token_usage_record" && len(r.Payload.Usage) > 0 && string(r.Payload.Usage) != "null":
			requests = append(requests, r.Payload.Usage)
			var u codexUsage
			if json.Unmarshal(r.Payload.Usage, &u) != nil {
				known = false
				continue
			}
			if r.Payload.ThreadID == thread || r.Payload.ThreadID == "" {
				peak = max(peak, u.InputTokens)
			}
			c, ok := requestCost(current, u)
			total, known = total+c, known && ok
			sum := usage[current]
			sum.InputTokens += u.fresh()
			sum.OutputTokens += u.OutputTokens
			sum.CacheReadInputTokens += u.CachedInputTokens
			sum.CacheCreationInputTokens += u.CacheWriteInputTokens
			sum.ReasoningOutputTokens += u.ReasoningOutputTokens
			usage[current] = sum
		}
	}
	if !known || len(requests) == 0 {
		return requests, usage, peak, nil
	}
	return requests, usage, peak, &total
}

func codexHomeOf(env map[string]string) string {
	if h := env["CODEX_HOME"]; h != "" {
		return h
	}
	return filepath.Join(launch.HomeDir(env), ".codex")
}

// quoteTOML — строка TOML в форме JSON: экранирование у них общее, кроме DEL —
// его TOML в базовой строке не пускает.
func quoteTOML(value any) string {
	data, _ := json.Marshal(value)
	return strings.ReplaceAll(string(data), "\x7f", `\u007f`)
}

// rulesFor — разрешённая правилом команда исполняется вне песочницы read-only:
// команды `allow` получают доступ за пределами песочницы (сокет демона, сеть).
func rulesFor(allow []string) string {
	var rules []string
	for _, c := range allow {
		rules = append(rules, "prefix_rule(pattern="+quoteTOML(strings.Split(c, " "))+`, decision="allow")`)
	}
	return strings.Join(rules, "\n") + "\n"
}

// codexEvent — событие `codex exec --json`: только читаемые поля.
type codexEvent struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`
	Item     struct {
		ID               string `json:"id"`
		Type             string `json:"type"`
		Command          string `json:"command"`
		Text             string `json:"text"`
		AggregatedOutput string `json:"aggregated_output"`
		ExitCode         *int   `json:"exit_code"`
		// У collab_tool_call: инструмент субагентов, задание и треды субагентов.
		Tool      string   `json:"tool"`
		Prompt    *string  `json:"prompt"`
		Receivers []string `json:"receiver_thread_ids"`
		Status    string   `json:"status"`
	} `json:"item"`
	Usage   codexUsage      `json:"usage"`
	Error   json.RawMessage `json:"error"`
	Message *string         `json:"message"`
}

// parser переводит строки `codex exec --json` в события agent. Kind — тип события codex, у события элемента после
// «/» добавлен тип элемента. turn.completed приносит расход одного хода, parser копит его по всему запуску.
func parser(model string) func([]byte) ([]*agent.Event, error) {
	lastMessage := ""
	var u codexUsage
	return func(raw []byte) ([]*agent.Event, error) {
		if !json.Valid(raw) {
			return nil, errors.New("строка не JSON")
		}
		var e codexEvent
		if json.Unmarshal(raw, &e) != nil {
			return nil, nil
		}
		item := e.Item
		out := &agent.Event{Raw: raw, Kind: e.Type}
		if item.Type != "" {
			out.Kind += "/" + item.Type
		}
		switch {
		case e.Type == "thread.started":
			out.Session = &agent.Session{ID: e.ThreadID}
		case e.Type == "item.started" && item.Type == "command_execution":
			call := &agent.Call{ID: item.ID, Name: "Bash", Input: map[string]any{"command": item.Command}, Command: item.Command}
			out.Turn = &agent.Turn{Blocks: []agent.Block{{Call: call}}}
		case e.Type == "item.completed" && item.Type == "agent_message":
			lastMessage = item.Text
			out.Turn = &agent.Turn{Blocks: []agent.Block{{Text: item.Text}}}
		case e.Type == "item.completed" && item.Type == "reasoning":
			out.Turn = &agent.Turn{Blocks: []agent.Block{{Thinking: item.Text}}}
		// shortcut: при multi_agent v2 codex не шлёт в поток ни запуск субагента, ни его события
		// (openai/codex#34919): видны только wait и иные вызовы, расход — в журналах сессии. Разбирать
		// журналы субагентов на ходу, если их работу нужно видеть в потоке.
		case e.Type == "item.started" && item.Type == "collab_tool_call":
			input := map[string]any{"receivers": item.Receivers}
			if item.Prompt != nil {
				input["prompt"] = *item.Prompt
			}
			out.Turn = &agent.Turn{Blocks: []agent.Block{{Call: &agent.Call{ID: item.ID, Name: item.Tool, Input: input}}}}
		case e.Type == "item.completed" && item.Type == "collab_tool_call":
			out.Replies = []agent.Reply{{CallID: item.ID, Text: item.Status, IsError: item.Status == "failed"}}
		case e.Type == "item.completed" && item.Type == "command_execution":
			failed := item.ExitCode == nil || *item.ExitCode != 0
			out.Replies = []agent.Reply{{CallID: item.ID, Text: item.AggregatedOutput, IsError: failed}}
		case e.Type == "turn.completed":
			u.InputTokens += e.Usage.InputTokens
			u.CachedInputTokens += e.Usage.CachedInputTokens
			u.CacheWriteInputTokens += e.Usage.CacheWriteInputTokens
			u.OutputTokens += e.Usage.OutputTokens
			u.ReasoningOutputTokens += e.Usage.ReasoningOutputTokens
			out.Result = &agent.Result{Text: lastMessage, Usage: map[string]agent.Usage{model: {InputTokens: u.fresh(),
				OutputTokens: u.OutputTokens, CacheReadInputTokens: u.CachedInputTokens, CacheCreationInputTokens: u.CacheWriteInputTokens,
				ReasoningOutputTokens: u.ReasoningOutputTokens}}}
		case e.Type == "turn.failed":
			var failure struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(e.Error, &failure) != nil || failure.Message == "" {
				failure.Message = "turn failed"
			}
			out.Failed, out.Result = true, &agent.Result{Text: failure.Message, IsError: true}
		case e.Type == "error":
			out.Stderr = string(raw)
			if e.Message != nil {
				out.Stderr = *e.Message
			}
		default:
			return nil, nil
		}
		return []*agent.Event{out}, nil
	}
}
func skillFiles(dir string, depth int) []string {
	if launch.Exists(filepath.Join(dir, "SKILL.md")) {
		return []string{filepath.Join(dir, "SKILL.md")}
	}
	// shortcut: глубже четырёх уровней скиллы дерева не ищутся — поднять, если codex найдёт там скилл.
	info, err := os.Stat(dir)
	if depth > 3 || err != nil || !info.IsDir() {
		return nil
	}
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		out = append(out, skillFiles(filepath.Join(dir, e.Name()), depth+1)...)
	}
	return out
}

// treeSkills — скиллы дерева: codex сам берёт их из `.codex/skills` и
// `.agents/skills` каждого каталога от cwd до корня репозитория, с вложенными,
// и выключаются они только поштучно, путём до SKILL.md.
func treeSkills(cwd string) []string {
	var roots, out []string
	for _, rel := range []string{".codex/skills", ".agents/skills"} {
		roots = append(roots, launch.UpToRepoRoot(cwd, rel)...)
	}
	for _, root := range roots {
		out = append(out, skillFiles(root, 0)...)
	}
	return out
}

// Gaps — чего не хватает окружению env для codex: рабочего бинарника или входа.
func Gaps(ctx context.Context, settings drivers.Settings, env map[string]string) []drivers.Gap {
	if missing := launch.BinaryGap(ctx, "codex", settings); missing != nil {
		return missing
	}
	auth := filepath.Join(codexHomeOf(env), "auth.json")
	for _, name := range codexAuth {
		if env[name] != "" {
			return nil
		}
	}
	if launch.Exists(auth) {
		return nil
	}
	return []drivers.Gap{{ID: "auth-codex", Message: "драйверу codex нечем авторизоваться: нет " + auth +
		" и не задана ни одна из " + strings.Join(codexAuth, ", ") + " — codex login"}}
}

// Driver запускает Codex CLI.
type Driver struct {
	settings  drivers.Settings
	env       []string
	runSkills string
	tmp       string
	auth      string
}

// New готовит драйвер; вход codex берёт из auth.json общего CODEX_HOME или из окружения.
func New(settings drivers.Settings, setup drivers.Setup) (*Driver, error) {
	auth := filepath.Join(codexHomeOf(setup.Env), "auth.json")
	from := "из окружения"
	if launch.Exists(auth) {
		from = auth
	}
	cmp.Or(setup.Logger, slog.Default()).Info("драйвер готов", "driver", "codex", "bin", settings.Bin, "auth", from)
	return &Driver{settings: settings, env: setup.Environ(settings, codexAuth),
		runSkills: setup.RunSkills, tmp: setup.Tmp, auth: auth}, nil
}

// sandboxed — запуск в строгой песочнице. Песочница — профиль прав codex: чтение только рабочего
// каталога, Readable запуска и драйвера, скиллов запуска и его HOME, сеть закрыта прокси без
// разрешённых доменов, unix-сокеты открыты. --sandbox read-only сокеты закрывает и профиль не
// применяет. CODEX_HOME общий: копия auth.json разорвала бы цепочку обновления токена входа.
// Его config.toml и правила запуск не читает — настройки драйвера идут аргументами -c, — а журнал
// сессии codex пишет туда же, и он находится по id сессии.
func (c *Driver) sandboxed(a drivers.Args) (agent.Command, error) {
	model, effort := a.Model, a.Effort
	home := c.home(a)
	if err := os.MkdirAll(home, 0o777); err != nil {
		return agent.Command{}, err
	}
	if c.runSkills != "" {
		if err := launch.LinkSkills(filepath.Join(home, ".agents", "skills"), c.runSkills, a.Skills); err != nil {
			return agent.Command{}, err
		}
	}
	readable := []string{`":root" = "deny"`, `":minimal" = "read"`}
	for _, dir := range append(append(a.Sandbox.Paths(a, c.runSkills), home), c.settings.Readable...) {
		readable = append(readable, quoteTOML(dir)+` = "read"`)
	}
	argv := []string{"exec", "--json", "--skip-git-repo-check", "--ignore-user-config", "--ignore-rules",
		"-C", a.Cwd, "-m", model,
		"-c", "model_reasoning_effort=" + quoteTOML(effort),
		"-c", `web_search="disabled"`,
		"-c", "skills.bundled.enabled=false",
		"-c", "features.network_proxy=true",
		"-c", `default_permissions="smith"`,
		"-c", `permissions.smith.extends=":read-only"`,
		"-c", "permissions.smith.filesystem={" + strings.Join(readable, ", ") + "}",
		"-c", "permissions.smith.network={enabled = true, dangerously_allow_all_unix_sockets = true}",
		"-c", `approval_policy="never"`, "-c", "allow_login_shell=false", "-c", "project_doc_max_bytes=0", "-c", subagents(a),
		"-c", noUpdateCheck,
	}
	// shortcut: текст идёт одним аргументом -c, а он в Linux не длиннее 128 КиБ; общий CODEX_HOME не даёт положить
	// его в config.toml запуска — искать иной путь, если системный промпт строгого этапа упрётся в предел.
	if a.Thinking {
		argv = append(argv, "-c", thinkingSummary)
	}
	text, err := instructions(a)
	if err != nil {
		return agent.Command{}, err
	}
	if text != "" {
		argv = append(argv, "-c", "developer_instructions="+quoteTOML(text))
	}
	if off := treeSkills(a.Cwd); len(off) > 0 {
		var toggles []string
		for _, path := range off {
			toggles = append(toggles, "{path = "+quoteTOML(path)+", enabled = false}")
		}
		argv = append(argv, "-c", "skills.config=["+strings.Join(toggles, ", ")+"]")
	}
	if a.Schema != "" {
		argv = append(argv, "--output-schema", a.Schema)
	}
	for _, f := range disabled {
		argv = append(argv, "--disable", f)
	}
	argv = append(argv, "-")
	return agent.Command{Path: c.settings.Bin, Argv: append(slices.Clone(c.settings.Args), argv...), Env: append(append(slices.Clone(c.env), a.StageEnv()...), "HOME="+home, "CODEX_HOME="+c.codexHome()),
		Dir: a.Cwd, Input: a.Prompt, Timeout: a.Timeout}, nil
}

// instructions — текст SystemPromptFile или пусто. Он идёт в developer_instructions: developer-сообщение поверх
// базового промпта, и кэш префикса делится между запусками с одним файлом.
func instructions(a drivers.Args) (string, error) {
	if a.SystemPromptFile == "" {
		return "", nil
	}
	text, err := os.ReadFile(a.SystemPromptFile)
	return string(text), err
}

// codexHome — общий CODEX_HOME пользователя.
func (c *Driver) codexHome() string { return filepath.Dir(c.auth) }

// home — HOME запуска.
func (c *Driver) home(a drivers.Args) string { return filepath.Join(c.tmp, "codex-"+a.Name) }

// Run запускает codex. Цены, usage отдельных запросов и лимитов подписки в потоке
// `--json` нет: исход берёт их из журнала сессии после выхода. Журнал сессии
// сохраняется в a.SessionDir, если он задан, — у запуска вне строгой песочницы.
func (c *Driver) Run(ctx context.Context, a drivers.Args, t *agent.Telemetry) (*agent.Outcome, error) {
	model, effort := a.Model, a.Effort
	var cmd agent.Command
	var err error
	if a.Sandbox.ReadOnlyCLI {
		cmd, err = c.command(a)
	} else {
		cmd, err = c.sandboxed(a)
	}
	if err != nil {
		return nil, err
	}
	p := agent.Start(ctx, cmd, t)
	tally := launch.Read(p, t, parser(model))
	o := tally.Outcome(p.Wait(), model, effort)
	codexHome := filepath.Join(c.home(a), ".codex")
	if !a.Sandbox.ReadOnlyCLI {
		codexHome = c.codexHome()
	}
	records := sessionRecords(codexHome, tally.SessionID)
	var usage map[string]agent.Usage
	var peak int64
	var cost *float64
	o.Requests, usage, peak, cost = sessionTotals(model, tally.SessionID, records)
	o.ContextTokens = max(o.ContextTokens, peak)
	if o.Result != nil { // запуск без итога стоит ноль, как у любого драйвера
		o.Cost = cost
		if len(o.Requests) > 0 {
			o.Usage = usage
		}
	}
	o.Limits = sessionLimits(records)
	if a.Sandbox.ReadOnlyCLI && a.SessionDir != "" && tally.SessionID != "" {
		// Без журнала сессии запуск не хуже: сбой сохранения его не роняет.
		if o.Resume, err = c.keepSession(a, tally.SessionID); err != nil {
			t.Logger().Warn("журнал сессии не сохранён", "err", err)
		}
	}
	return o, nil
}

// keepSession сохраняет конфиг, правила и журнал сессии запуска и возвращает команду её продолжения.
func (c *Driver) keepSession(a drivers.Args, sessionID string) (string, error) {
	codexHome, dir := filepath.Join(c.home(a), ".codex"), a.SessionDir
	for _, name := range []string{"config.toml", "rules", "sessions"} {
		if err := launch.KeepRedacted(filepath.Join(codexHome, name), filepath.Join(dir, name)); err != nil {
			return "", err
		}
	}
	// Вход — из обычного места пользователя ссылкой: копия кредов в артефактах не лежит.
	auth := ""
	if launch.Exists(c.auth) {
		auth = "ln -sf " + shellescape.Quote(c.auth) + " " + shellescape.Quote(filepath.Join(dir, "auth.json")) + " && "
	}
	return auth + "CODEX_HOME=" + shellescape.Quote(dir) + " " + c.settings.Bin + " exec resume --skip-git-repo-check -c " +
		shellescape.Quote("model="+quoteTOML(a.Model)) + " -c " + shellescape.Quote("model_reasoning_effort="+quoteTOML(a.Effort)) + " " + sessionID, nil
}

// command — свой HOME и CODEX_HOME на запуск: личные скиллы codex берёт из HOME —
// там только скиллы запуска; конфиг и правила — из CODEX_HOME, а правила у запусков
// разные. Журнал сессии остаётся в CODEX_HOME запуска: по нему считаются цена и
// размер контекста. SystemPromptFile — `developer_instructions` в config.toml:
// developer-сообщение поверх базового промпта, и кэш префикса делится между
// запусками. Аргументом `-c` текст не пройдёт: один аргумент в Linux ограничен 128 килобайтами.
func (c *Driver) command(a drivers.Args) (agent.Command, error) {
	model, effort := a.Model, a.Effort
	home := c.home(a)
	codexHome := filepath.Join(home, ".codex")
	if err := os.MkdirAll(filepath.Join(codexHome, "rules"), 0o777); err != nil {
		return agent.Command{}, err
	}
	if err := os.WriteFile(filepath.Join(codexHome, "rules", rulesFile), []byte(rulesFor(a.Allow)), 0o666); err != nil {
		return agent.Command{}, err
	}
	if launch.Exists(c.auth) {
		if err := launch.CopyFile(c.auth, filepath.Join(codexHome, "auth.json")); err != nil {
			return agent.Command{}, err
		}
	}
	type skillToggle struct {
		Path    string `toml:"path"`
		Enabled bool   `toml:"enabled"`
	}
	var config struct {
		DeveloperInstructions string `toml:"developer_instructions,omitempty"`
		// Login-шелл читает /etc/profile образа и сбрасывает PATH — команды запуска из него пропадают.
		AllowLoginShell bool `toml:"allow_login_shell"`
		Skills          struct {
			Config []skillToggle `toml:"config,omitempty"`
		} `toml:"skills,omitempty"`
	}
	var err error
	if config.DeveloperInstructions, err = instructions(a); err != nil {
		return agent.Command{}, err
	}
	for _, path := range treeSkills(a.Cwd) {
		config.Skills.Config = append(config.Skills.Config, skillToggle{Path: path})
	}
	data, err := toml.Marshal(config)
	if err != nil {
		return agent.Command{}, err
	}
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), data, 0o666); err != nil {
		return agent.Command{}, err
	}
	if c.runSkills != "" {
		if err := launch.LinkSkills(filepath.Join(home, ".agents", "skills"), c.runSkills, a.Skills); err != nil {
			return agent.Command{}, err
		}
	}
	argv := []string{"exec", "--json", "--sandbox", "read-only", "--skip-git-repo-check", "-c", "skills.bundled.enabled=false",
		"-m", model, "-c", "model_reasoning_effort=" + quoteTOML(effort), "-c", `approval_policy="never"`,
		"-c", subagents(a), "-c", noUpdateCheck}
	if !a.ProjectInstructions {
		argv = append(argv, "-c", "project_doc_max_bytes=0")
	}
	if a.Thinking {
		argv = append(argv, "-c", thinkingSummary)
	}
	if a.Schema != "" {
		argv = append(argv, "--output-schema", a.Schema)
	}
	argv = append(argv, "-")
	env := append(append(slices.Clone(c.env), a.StageEnv()...), "HOME="+home, "CODEX_HOME="+codexHome)
	return agent.Command{Path: c.settings.Bin, Argv: append(slices.Clone(c.settings.Args), argv...), Env: env, Dir: a.Cwd, Input: a.Prompt, Timeout: a.Timeout}, nil
}
