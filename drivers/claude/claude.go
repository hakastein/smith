// Package claude — драйвер Claude Code.
package claude

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"al.essio.dev/pkg/shellescape"
	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/internal/launch"
)

// Claude Code — бинарник `claude` из PATH, пока Settings.Bin не задал иной.
func init() {
	drivers.Register("claude", drivers.Factory{Defaults: drivers.Settings{Bin: "claude"}, Gaps: Gaps,
		New: func(s drivers.Settings, setup drivers.Setup) (drivers.Driver, error) { return New(s, setup) }})
}

var login = launch.Login{
	DirVar:  "CLAUDE_CONFIG_DIR",
	HomeDir: ".claude",
	File:    ".credentials.json",
	Vars:    []string{"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN"},
	Hint:    "claude /login",
}

// Читающие команды Claude Code пропускает сам, а их пишущие формы отбивает:
// выписывать нужно только то, чего он read-only не считает.
var allowedTools = []string{"Read", "Grep", "Glob", "Skill"}

// systemDirs — что команде в строгой песочнице нужно для запуска: программы,
// библиотеки и настройки системы.
var systemDirs = []string{"/usr", "/bin", "/lib", "/lib64", "/etc"}

// Инструменты вне read-only запуска: их описания едут в каждый промпт, а вызов
// стоит хода. Skill остаётся — им грузятся скиллы запуска.
var disallowedTools = []string{
	"Edit", "Write", "NotebookEdit", "Task", "Agent", "Workflow", "ToolSearch", "ListAgents",
	"ReportFindings", "WebFetch", "WebSearch",
	"TaskCreate", "TaskGet", "TaskList", "TaskOutput", "TaskStop", "TaskUpdate",
	"CronCreate", "CronDelete", "CronList",
	"Monitor", "PushNotification", "RemoteTrigger", "ScheduleWakeup", "SendMessage",
	"DesignSync", "EnterWorktree", "ExitWorktree",
}

// Серверы MCP агенту не даются вовсе: без строгого флага он подхватил бы
// .mcp.json дерева и коннекторы аккаунта.
var noMCP = []string{"--mcp-config", `{"mcpServers":{}}`, "--strict-mcp-config"}

// Память проекта: Claude Code читает AGENTS.md сам, не только через импорт из
// CLAUDE.md, поэтому исключать без инструкций проекта нужно оба.
var projectMemoryFiles = []string{"**/CLAUDE.md", "**/CLAUDE.local.md", "**/AGENTS.md"}

// Имя плагина со скиллами запуска — пространство имён скиллов в Skill: одноимённый скилл
// из `.claude/skills` дерева иначе перехватил бы голое имя.
const stagePlugin = "stage"

// treeSkillsOff — скиллы дерева из `.claude/skills` Claude Code грузит вместе с
// памятью проекта, и выключаются они только поштучно, по имени.
// shortcut: `.claude/skills` во вложенных каталогах дерева, которые Claude Code
// подхватывает по ходу чтения, не выключаются — выключать, если такие появятся.
func treeSkillsOff(cwd string) map[string]string {
	off := map[string]string{}
	for _, root := range launch.UpToRepoRoot(cwd, ".claude/skills") {
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			if launch.Exists(filepath.Join(root, e.Name(), "SKILL.md")) {
				off[e.Name()] = "off"
			}
		}
	}
	return off
}

// Шаблон со звёздочкой — префикс, и вызов без аргументов ему не отвечает:
// каждая команда разрешается обеими формами.
func bashRules(allow []string) []string {
	var rules []string
	for _, c := range allow {
		rules = append(rules, "Bash("+c+")", "Bash("+c+" *)")
	}
	return rules
}

// Gaps — чего не хватает окружению env для claude: рабочего бинарника или входа. В macOS вход без файла и
// переменных — запись Keychain каталога конфигурации; недоступный Keychain (сессия SSH) — тоже пробел.
func Gaps(ctx context.Context, settings drivers.Settings, env map[string]string) []drivers.Gap {
	if missing := launch.BinaryGap(ctx, "claude", settings); missing != nil {
		return missing
	}
	over := settings.Over(env, login.Names())
	gaps := login.Gap("claude", over)
	kc := newKeychain(over)
	if gaps == nil || kc == nil {
		return gaps
	}
	service := serviceFor(over[login.DirVar])
	_, err := kc.read(ctx, service)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errNoItem):
		gaps[0].Message = "драйверу claude нечем авторизоваться: нет " + login.Path(over) + ", записи Keychain «" + service +
			"» и ни одной из " + strings.Join(login.Vars, ", ") + " — " + login.Hint
		return gaps
	default:
		return []drivers.Gap{{ID: gaps[0].ID, Message: "драйвер claude не читает вход из Keychain: " + err.Error() +
			". В сессии SSH Keychain нужно разблокировать (security unlock-keychain) либо задать CLAUDE_CODE_OAUTH_TOKEN из claude setup-token"}}
	}
}

// Driver запускает Claude Code.
type Driver struct {
	settings    drivers.Settings
	env         []string
	runSkills   string
	tmp         string
	configDir   string
	credentials string
	mirror      *mirror
	logger      *slog.Logger
}

// New готовит драйвер: приватный CLAUDE_CONFIG_DIR с копией входа, чтобы личные
// настройки, хуки и плагины разработчика в запуск не попали. Вход берётся из файла, а в macOS
// без файла и переменных входа — из Keychain; обновлённый токен возвращается туда же (mirror).
// Заданный снаружи каталог берётся как есть — его готовил запускающий.
func New(settings drivers.Settings, setup drivers.Setup) (*Driver, error) {
	names := login.Names()
	over := settings.Over(setup.Env, names)
	credentials := login.Path(over)
	configDir := over[login.DirVar]
	logger := cmp.Or(setup.Logger, slog.Default())
	var m *mirror
	if configDir == "" {
		dir, err := os.MkdirTemp(setup.Tmp, "claude-")
		if err != nil {
			return nil, err
		}
		configDir = dir
		m = &mirror{private: configDir, kc: newKeychain(over)}
		switch {
		case launch.Exists(credentials):
			m.file = credentials
		case m.kc == nil || slices.ContainsFunc(login.Vars, func(name string) bool { return over[name] != "" }):
			m = nil
		}
		if m != nil {
			if err := m.pull(context.Background()); err != nil {
				return nil, err
			}
		}
	}
	logger.Info("драйвер готов", "driver", "claude", "bin", settings.Bin, "config_dir", configDir)
	env := setup.Environ(settings, names)
	env = append(env,
		// Потолок ожидания фоновых задач снят: верхняя граница и так есть — таймаут запуска.
		"CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS=0",
		// Встроенные скиллы Claude Code агенту не нужны, а их описания едут в каждый промпт.
		"CLAUDE_CODE_DISABLE_BUNDLED_SKILLS=1",
		// Заголовок атрибуции — первый блок системного промпта, и в нём отпечаток
		// задания: префикс кэша расходился бы на первом же блоке.
		"CLAUDE_CODE_ATTRIBUTION_HEADER=0",
		// Кэш промпта на 5 минут вместо часа: запись стоит 1.25 базовой цены
		// вместо 2, а ходы агента идут с паузой в секунды.
		"FORCE_PROMPT_CACHING_5M=1",
		// Версию бинарника задаёт окружение запуска.
		"DISABLE_AUTOUPDATER=1",
		"CLAUDE_CONFIG_DIR="+configDir,
	)
	return &Driver{settings: settings, env: env, runSkills: setup.RunSkills, tmp: setup.Tmp, configDir: configDir,
		credentials: credentials, mirror: m, logger: logger}, nil
}

// Run запускает Claude Code; журнал сессии сохраняется в a.SessionDir, если он задан.
func (c *Driver) Run(ctx context.Context, a drivers.Args, t *agent.Telemetry) (*agent.Outcome, error) {
	if err := c.pull(ctx); err != nil {
		return nil, err
	}
	defer c.push(ctx, t.Logger())
	cmd, err := c.command(a)
	if err != nil {
		return nil, err
	}
	p := agent.Start(ctx, cmd, t)
	tally := launch.Read(p, t, parser(c.settings.Prices))
	o := tally.Outcome(p.Wait(), a.Model, a.Effort)
	if a.SessionDir != "" && tally.SessionID != "" {
		// Без журнала сессии запуск не хуже: сбой сохранения его не роняет.
		if o.Resume, err = c.keepSession(a, tally.SessionID); err != nil {
			t.Logger().Warn("журнал сессии не сохранён", "err", err)
		}
	}
	return o, nil
}

// Limits — окна подписки входа экземпляра. Опрос может обновить токен, поэтому вход сверяется как и у Run.
func (c *Driver) Limits(ctx context.Context, model string) (*agent.Limits, error) {
	if err := c.pull(ctx); err != nil {
		return nil, err
	}
	defer c.push(ctx, c.logger)
	return Limits(ctx, c.settings, c.env, model)
}

func (c *Driver) pull(ctx context.Context) error {
	if c.mirror == nil {
		return nil
	}
	return c.mirror.pull(ctx)
}

// push — сбой возврата входа запуск не роняет, но идёт в лог: вход пользователя после него мог устареть.
func (c *Driver) push(ctx context.Context, logger *slog.Logger) {
	if c.mirror == nil {
		return
	}
	if err := c.mirror.push(context.WithoutCancel(ctx)); err != nil {
		logger.Warn("обновлённый вход claude не возвращён пользователю", "err", err)
	}
}

// command — задание уходит в stdin, а не аргументом `-p <текст>`: один аргумент
// командной строки в Linux ограничен 128 килобайтами. SystemPromptFile — в
// системном промпте: у запусков одной модели с одним файлом он одинаковый, и кэш,
// записанный первым запуском, читают остальные. Скиллы запуска — его плагин `stage`, скиллы
// дерева выключены.
func (c *Driver) command(a drivers.Args) (agent.Command, error) {
	settings := map[string]any{"skillOverrides": treeSkillsOff(a.Cwd)}
	if !a.ProjectInstructions {
		settings["claudeMdExcludes"] = projectMemoryFiles
	}
	plugin := ""
	if c.runSkills != "" {
		plugin = filepath.Join(c.tmp, "claude-plugin-"+a.Name)
		if err := os.MkdirAll(filepath.Join(plugin, ".claude-plugin"), 0o777); err != nil {
			return agent.Command{}, err
		}
		if err := os.WriteFile(filepath.Join(plugin, ".claude-plugin", "plugin.json"), []byte(`{"name":"`+stagePlugin+`"}`+"\n"), 0o666); err != nil {
			return agent.Command{}, err
		}
		if err := launch.LinkSkills(filepath.Join(plugin, "skills"), c.runSkills, a.Skills); err != nil {
			return agent.Command{}, err
		}
	}
	allowed, disallowed := allowedTools, disallowedTools
	if a.Subagents {
		// shortcut: субагенты из `.claude/agents` дерева и --add-dir запуску доступны — запрещать их по имени
		// (`Agent(<name>)`), если запуску нужны только встроенные.
		disallowed = slices.DeleteFunc(slices.Clone(disallowed), func(tool string) bool { return tool == "Agent" || tool == "Task" })
	}
	var addDirs []string
	if !a.Sandbox.ReadOnlyCLI {
		// Голые Read, Grep и Glob открыли бы чтение любого пути: без них Claude Code читает только
		// рабочий каталог и --add-dir. Команды закрывает песочница ОС (bubblewrap и socat), а без
		// неё запуск не стартует.
		allowed = []string{"Skill"}
		readable := append(a.Sandbox.Paths(a, c.runSkills), c.settings.Readable...)
		if plugin != "" {
			readable = append(readable, plugin)
		}
		addDirs = readable[1:] // первым — каталог контекста, он рабочий
		settings["sandbox"] = map[string]any{"enabled": true, "failIfUnavailable": true, "allowUnsandboxedCommands": false,
			"filesystem": map[string]any{"denyRead": []string{"/"}, "allowRead": append(slices.Clone(systemDirs), readable...)},
			"network":    map[string]any{"allowedDomains": []string{}, "allowAllUnixSockets": true}}
	}
	settingsJSON, err := json.Marshal(settings)
	if err != nil {
		return agent.Command{}, err
	}
	argv := []string{
		"-p",
		"--setting-sources", "project",
		"--settings", string(settingsJSON),
		// Без dontAsk список ниже ничего не запрещает: в headless всё, что в
		// интерактиве спросило бы подтверждение, молча исполняется.
		"--permission-mode", "dontAsk",
		"--model", a.Model,
		"--effort", a.Effort,
		"--allowedTools", strings.Join(append(slices.Clone(allowed), bashRules(a.Allow)...), " "),
		"--disallowedTools", strings.Join(disallowed, " "),
	}
	argv = append(argv, noMCP...)
	if a.Subagents {
		// Без флага субагент шлёт в поток только вызовы инструментов и их ответы, без текста и размышлений.
		argv = append(argv, "--forward-subagent-text")
	}
	if a.Thinking {
		// Без флага API отдаёт блоки размышлений пустыми.
		argv = append(argv, "--thinking-display", "summarized")
	}
	if plugin != "" {
		argv = append(argv, "--plugin-dir", plugin)
	}
	for _, dir := range addDirs {
		argv = append(argv, "--add-dir", dir)
	}
	// Состояние git и окружения Claude Code иначе пишет в системный промпт, и
	// запись артефактов прогона меняла бы его между запусками.
	argv = append(argv, "--exclude-dynamic-system-prompt-sections")
	if a.SystemPromptFile != "" {
		argv = append(argv, "--append-system-prompt-file", a.SystemPromptFile)
	}
	if a.Schema != "" {
		// --json-schema ждёт текст схемы, а не путь к файлу.
		schema, err := os.ReadFile(a.Schema)
		if err != nil {
			return agent.Command{}, err
		}
		argv = append(argv, "--json-schema", string(schema))
	}
	argv = append(argv, "--output-format", "stream-json", "--include-partial-messages", "--verbose")
	return agent.Command{Path: c.settings.Bin, Argv: append(slices.Clone(c.settings.Args), argv...), Env: append(slices.Clone(c.env), a.StageEnv()...), Dir: a.Cwd, Input: a.Prompt,
		Timeout: a.Timeout}, nil
}

// keepSession — сессия лежит в projects/<каталог>/<id>.jsonl конфига; по ней же Claude Code её и продолжает.
func (c *Driver) keepSession(a drivers.Args, sessionID string) (string, error) {
	dir := a.SessionDir
	projects := filepath.Join(c.configDir, "projects")
	file := sessionID + ".jsonl"
	entries, _ := os.ReadDir(projects)
	project := ""
	for _, e := range entries {
		if launch.Exists(filepath.Join(projects, e.Name(), file)) {
			project = e.Name()
			break
		}
	}
	if project == "" {
		return "", nil
	}
	if err := launch.KeepRedacted(filepath.Join(projects, project, file), filepath.Join(dir, "projects", project, file)); err != nil {
		return "", err
	}
	// Вход — из обычного места пользователя ссылкой: копия кредов в артефактах не лежит. Вход из Keychain
	// идёт токеном доступа в переменной: такой запуск токен не обновляет и вход пользователя не разрывает.
	auth := ""
	switch {
	case launch.Exists(c.credentials):
		auth = "ln -sf " + shellescape.Quote(c.credentials) + " " + shellescape.Quote(filepath.Join(dir, ".credentials.json")) + " && "
	case c.mirror != nil && c.mirror.file == "":
		auth = "CLAUDE_CODE_OAUTH_TOKEN=\"$(security find-generic-password -a " + shellescape.Quote(c.mirror.kc.account) +
			" -s " + shellescape.Quote(serviceFor("")) + " -w | plutil -extract claudeAiOauth.accessToken raw -o - -)\" "
	}
	return auth + "CLAUDE_CONFIG_DIR=" + shellescape.Quote(dir) + " " + c.settings.Bin + " -p --resume " + sessionID +
		" --model " + shellescape.Quote(a.Model) + " --effort " + shellescape.Quote(a.Effort), nil
}
