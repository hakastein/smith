// Package antigravity — драйвер Antigravity CLI (agy).
package antigravity

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/internal/acp"
	"github.com/hakastein/smith/internal/launch"
)

func init() {
	drivers.Register("antigravity", drivers.Factory{Defaults: drivers.Settings{Bin: "agy"}, Gaps: Gaps,
		New: func(s drivers.Settings, setup drivers.Setup) (drivers.Driver, error) { return New(s, setup) }})
}

const tokenFile = "antigravity-oauth-token"

var login = launch.Login{
	HomeDir: filepath.Join(".gemini", "antigravity-cli"),
	File:    tokenFile,
	Hint:    "войдите в agy",
}

const stageAgent = "smith"

var (
	readTools     = []string{"view_file", "list_dir", "find_by_name", "grep_search", "run_command", "command_status"}
	subagentTools = []string{"invoke_subagent", "manage_subagents", "send_message", "wait"}
)

// Запрет write_file(*) монтирует в песочницу и рабочий каталог только на чтение.
var deny = []string{"write_file(*)", "read_url(*)", "execute_url(*)", "mcp(*)"}

func cliDir(home string) string { return filepath.Join(home, ".gemini", "antigravity-cli") }

// Gaps — чего не хватает окружению env для agy.
func Gaps(ctx context.Context, settings drivers.Settings, env map[string]string) []drivers.Gap {
	if missing := launch.BinaryGap(ctx, "antigravity", settings); missing != nil {
		return missing
	}
	return login.Gap("antigravity", settings.Over(env, login.Names()))
}

// Driver запускает Antigravity CLI.
type Driver struct {
	settings  drivers.Settings
	env       []string
	runSkills string
	tmp       string
	token     string
}

// New готовит драйвер.
func New(settings drivers.Settings, setup drivers.Setup) (*Driver, error) {
	names := login.Names()
	token := login.Path(settings.Over(setup.Env, names))
	cmp.Or(setup.Logger, slog.Default()).Info("драйвер готов", "driver", "antigravity", "bin", settings.Bin, "auth", token)
	return &Driver{settings: settings, env: setup.Environ(settings, names), runSkills: setup.RunSkills, tmp: setup.Tmp,
		token: token}, nil
}

func (c *Driver) Run(ctx context.Context, a drivers.Args, t *agent.Telemetry) (*agent.Outcome, error) {
	cmd, err := c.command(a)
	if err != nil {
		return nil, err
	}
	out := acp.Run(ctx, cmd, t, acp.Options{Cwd: a.Cwd, Model: a.Model, Effort: a.Effort, Thinking: a.Thinking,
		Prompt: a.Prompt, Schema: a.Schema, Allow: a.Allow, Command: commandLine, Status: apiStatus,
		Spawn: "invoke_subagent", Child: child})
	if out.Result != nil {
		out.Cost = c.settings.Prices.Total(out.Usage, baseModel)
		out.Result.Cost = out.Cost
	}
	if out.Limits, err = Limits(ctx, c.settings, cmd.Env, a.Model); err != nil {
		t.Logger().Warn("лимиты подписки не прочитаны", "err", err)
	}
	if id := sessionID(out); a.SessionDir != "" && id != "" {
		if out.Resume, err = c.keepSession(a, id); err != nil {
			t.Logger().Warn("сессия не сохранена", "err", err)
		}
	}
	return out, nil
}

// Limits — окна квоты входа экземпляра для модели model, при пустом model — окна всех квот.
func (c *Driver) Limits(ctx context.Context, model string) (*agent.Limits, error) {
	return Limits(ctx, c.settings, c.env, model)
}

// Уровни усилия в ID моделей agy по возрастанию: в этом порядке их перечисляет ModelCheck.Offered.
var effortLevels = []string{"low", "medium", "high", "xhigh", "max"}

func splitLevel(id string) (base, level string) {
	for _, l := range effortLevels {
		if b, ok := strings.CutSuffix(id, "-"+l); ok && b != "" {
			return b, l
		}
	}
	return id, ""
}

func baseModel(model string) string {
	base, _ := splitLevel(model)
	return base
}

func query(ctx context.Context, settings drivers.Settings, env []string, args ...string) ([]byte, error) {
	if env == nil {
		env = os.Environ()
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, settings.Bin, append(slices.Clone(settings.Args), args...)...)
	cmd.Env = append(slices.Clone(env), "AGY_CLI_DISABLE_AUTO_UPDATE=true")
	agent.Group(cmd)
	data, err := cmd.Output()
	if err != nil {
		// Добавляем stderr в ошибку, потому что причину отказа, например отсутствие входа, agy пишет только туда.
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			if stderr := strings.TrimRight(string(exit.Stderr), "\r\n"); strings.TrimSpace(stderr) != "" {
				return nil, fmt.Errorf("%w: %s", err, stderr)
			}
		}
		return nil, err
	}
	return data, nil
}

type usageReport struct {
	Command struct {
		Data struct {
			Groups []struct {
				Buckets []struct {
					ID                string   `json:"id"`
					Window            string   `json:"window"`
					RemainingFraction *float64 `json:"remaining_fraction"`
					ResetTime         string   `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

var usageWindows = map[string]string{"5h": "five_hour", "weekly": "seven_day"}

var quotaNames = map[string]string{"3p": "claude_gpt"}

// Limits — окна квоты, под которой вошёл agy из settings, с окружением env (nil — окружение процесса).
//
// У моделей Gemini и у остальных моделей квоты раздельные: model с префиксом gemini- выбирает окна Gemini, любой
// другой — окна остальных моделей, five_hour и seven_day. Пустой model выбирает окна всех квот, и имя окна начинается с
// квоты: gemini_five_hour, claude_gpt_five_hour. Status равен rejected, когда хоть одно выбранное окно израсходовано.
// Limits не тратит токенов.
//
// Ошибка — agy не ответил или не назвал окон квоты model.
func Limits(ctx context.Context, settings drivers.Settings, env []string, model string) (*agent.Limits, error) {
	data, err := query(ctx, settings, env, "usage", "--json")
	if err != nil {
		return nil, err
	}
	var report usageReport
	if err := json.Unmarshal(data, &report); err != nil {
		return nil, err
	}
	group := ""
	switch {
	case strings.HasPrefix(model, "gemini-"):
		group = "gemini"
	case model != "":
		group = "3p"
	}
	status := "allowed"
	out := &agent.Limits{Status: &status, Windows: map[string]agent.Window{}}
	for _, g := range report.Command.Data.Groups {
		for _, b := range g.Buckets {
			name, ok := usageWindows[b.Window]
			quota, _, _ := strings.Cut(b.ID, "-")
			if !ok || group != "" && quota != group || b.RemainingFraction == nil {
				continue
			}
			if group == "" {
				name = cmp.Or(quotaNames[quota], quota) + "_" + name
			}
			w := agent.Window{UsedPercent: (1 - *b.RemainingFraction) * 100}
			if at, err := time.Parse(time.RFC3339, b.ResetTime); err == nil {
				unix := at.Unix()
				w.ResetsAt = &unix
			}
			if *b.RemainingFraction <= 0 {
				status = "rejected"
			}
			out.Windows[name] = w
		}
	}
	if len(out.Windows) == 0 {
		return nil, fmt.Errorf("в отчёте agy usage нет окон для модели %q", model)
	}
	return out, nil
}

func sessionID(o *agent.Outcome) string {
	for _, e := range o.Events {
		if e.Session != nil {
			return e.Session.ID
		}
	}
	return ""
}

func (c *Driver) keepSession(a drivers.Args, id string) (string, error) {
	from, to := filepath.Join(cliDir(c.home(a)), "conversations"), cliDir(a.SessionDir)
	for _, suffix := range []string{".db", ".db-wal", ".db-shm"} {
		if err := launch.KeepMasked(filepath.Join(from, id+suffix), filepath.Join(to, "conversations", id+suffix)); err != nil {
			return "", err
		}
	}
	token := filepath.Join(to, tokenFile)
	if err := writeJSON(filepath.Join(to, "settings.json"), c.settingsOf(a, a.SessionDir, token)); err != nil {
		return "", err
	}
	auth := ""
	if launch.Exists(c.token) {
		auth = "ln -sf " + shellescape.Quote(c.token) + " " + shellescape.Quote(token) + " && "
	}
	command := auth + "HOME=" + shellescape.Quote(a.SessionDir) + " AGY_CLI_DISABLE_AUTO_UPDATE=true " + c.settings.Bin +
		" --conversation " + id
	if a.Model != "" {
		command += " --model " + shellescape.Quote(a.Model)
	}
	if a.Effort != "" {
		command += " --effort " + shellescape.Quote(a.Effort)
	}
	return command + " -p", nil
}

func (c *Driver) home(a drivers.Args) string { return filepath.Join(c.tmp, "antigravity-"+a.Name) }

// Свой HOME: agy берёт настройки, скиллы, правила, агентов, хуки и MCP пользователя из ~/.gemini.
func (c *Driver) command(a drivers.Args) (agent.Command, error) {
	home := c.home(a)
	cli, config := cliDir(home), filepath.Join(home, ".gemini", "config")
	for _, dir := range []string{cli, filepath.Join(config, "agents")} {
		if err := os.MkdirAll(dir, 0o777); err != nil {
			return agent.Command{}, err
		}
	}
	token := filepath.Join(cli, tokenFile)
	if launch.Exists(c.token) {
		if err := launch.CopyFile(c.token, token); err != nil {
			return agent.Command{}, err
		}
	}
	if c.runSkills != "" {
		// Скиллы из antigravity-cli/skills старше одноимённых скиллов дерева, и исключения манифеста их не прячут.
		if err := launch.LinkSkills(filepath.Join(cli, "skills"), c.runSkills, a.Skills); err != nil {
			return agent.Command{}, err
		}
	}
	files := map[string]any{
		filepath.Join(cli, "settings.json"):  c.settingsOf(a, home, token),
		filepath.Join(config, "skills.json"): map[string]any{"exclude": treeSkills(a.Cwd)},
		// Встроенный плагин swarm agy включает сам, пока config.json его не выключил.
		filepath.Join(config, "config.json"): map[string]any{"plugins": map[string]any{"swarm": map[string]bool{"enabled": false}}},
	}
	if !a.ProjectInstructions {
		files[filepath.Join(config, "rules.json")] = map[string]any{"exclude": treeRules(a.Cwd)}
	}
	for path, value := range files {
		if err := writeJSON(path, value); err != nil {
			return agent.Command{}, err
		}
	}
	text, err := agentFile(a)
	if err != nil {
		return agent.Command{}, err
	}
	if err := os.WriteFile(filepath.Join(config, "agents", stageAgent+".md"), []byte(text), 0o666); err != nil {
		return agent.Command{}, err
	}
	// Бинарник и его версию задаёт окружение запуска. Обновление agy выключает только значение true: с 1 он
	// запускает фоновое обновление.
	env := append(append(slices.Clone(c.env), a.StageEnv()...), "HOME="+home, "AGY_CLI_DISABLE_AUTO_UPDATE=true")
	return agent.Command{Path: c.settings.Bin, Argv: append(slices.Clone(c.settings.Args), "acp", "--agent", stageAgent), Env: env, Dir: a.Cwd,
		Timeout: a.Timeout}, nil
}

// Строгая песочница — песочница терминала agy: команды без подтверждения, пути read_file — только на чтение, сети
// нет; команду вне неё headless-запуск отклоняет.
func (c *Driver) settingsOf(a drivers.Args, home, token string) map[string]any {
	// Файл входа лежит в HOME запуска, а песочница его монтирует.
	denied := append(slices.Clone(deny), "read_file("+token+")")
	var allowed []string
	settings := map[string]any{"agentMode": "", "artifactReviewPolicy": "always-proceed"}
	if a.Sandbox.ReadOnlyCLI {
		allowed = append(allowed, "read_file(*)")
		for _, command := range a.Allow {
			allowed = append(allowed, "command("+command+")")
		}
		settings["toolPermission"] = "request-review"
	} else {
		for _, path := range append(append(a.Sandbox.Paths(a, c.runSkills), c.settings.Readable...), filepath.Join(cliDir(home), "skills")) {
			allowed = append(allowed, "read_file("+path+")")
		}
		settings["enableTerminalSandbox"] = true
		settings["toolPermission"] = "proceed-in-sandbox"
	}
	settings["permissions"] = map[string]any{"allow": allowed, "deny": denied}
	return settings
}

func agentFile(a drivers.Args) (string, error) {
	tools := slices.Clone(readTools)
	if a.Subagents {
		tools = append(tools, subagentTools...)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "---\nname: %s\ndescription: Агент этапа.\nsubagent: true\nagents:\n  - %s\ntools:\n", stageAgent, stageAgent)
	for _, tool := range tools {
		fmt.Fprintf(&b, "  - %s\n", tool)
	}
	b.WriteString("---\n")
	if a.SystemPromptFile != "" {
		text, err := os.ReadFile(a.SystemPromptFile)
		if err != nil {
			return "", err
		}
		b.Write(text)
	}
	return b.String(), nil
}

// customizationDirs — каталоги настроек дерева: agy ищет их в cwd и выше до корня репозитория.
var customizationDirs = []string{".agents", ".agent", "_agents", "_agent"}

// treeSkills — имена скиллов дерева; agy грузит их на один уровень вглубь каталога skills.
// shortcut: скиллы из манифестов дерева (`.agents/skills.json`) не выключаются — читать манифесты, если такие появятся.
func treeSkills(cwd string) []string {
	names := []string{}
	for _, dir := range customizationDirs {
		for _, root := range launch.UpToRepoRoot(cwd, filepath.Join(dir, "skills")) {
			entries, _ := os.ReadDir(root)
			for _, e := range entries {
				if launch.Exists(filepath.Join(root, e.Name(), "SKILL.md")) {
					names = append(names, e.Name())
				}
			}
		}
	}
	return names
}

func treeRules(cwd string) []string {
	names := []string{"AGENTS.md", "GEMINI.md"}
	for _, dir := range customizationDirs {
		for _, root := range launch.UpToRepoRoot(cwd, filepath.Join(dir, "rules")) {
			entries, _ := os.ReadDir(root)
			for _, e := range entries {
				if strings.HasSuffix(e.Name(), ".md") {
					names = append(names, e.Name())
				}
			}
		}
	}
	return names
}

func writeJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

func child(callID string) string {
	conversation, _, ok := strings.Cut(callID, ":")
	if !ok {
		return ""
	}
	return conversation
}

func commandLine(raw json.RawMessage) string {
	var input struct{ CommandLine string }
	json.Unmarshal(raw, &input)
	return input.CommandLine
}

// Отказ (квота, вход) agy сообщает только текстом ошибки, без кода ответа API.
var (
	quotaText = regexp.MustCompile(`(?i)quota`)
	authText  = regexp.MustCompile(`(?i)authentication required|eligibility check failed`)
)

func apiStatus(text string) *int {
	status := 0
	switch {
	case quotaText.MatchString(text):
		status = 429
	case authText.MatchString(text):
		status = 403
	default:
		return nil
	}
	return &status
}
