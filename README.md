# smith

Go-библиотека для запуска headless-агентов — Claude Code, Codex, Antigravity CLI и любого агента с
[Agent Client Protocol](https://agentclientprotocol.com) — над задачей из вашего сервиса.

smith запускает CLI агента в песочнице, выдаёт ему ровно те скиллы и команды, которые нужны для задачи, и возвращает
результат в одной форме для всех CLI: ответ, события, токены, размер контекста и цену.

## Возможности

- **Изолированные скиллы и инструменты.** Каждый запуск видит только свои скиллы и свои команды. Личные настройки,
  хуки, плагины и скиллы пользователя машины в запуск не попадают.
- **Команды агента на Go.** Команда, которую вызывает агент, исполняется обработчиком в вашем сервисе: агент получает
  её вывод, а секреты, сеть и доступ к API остаются на стороне сервиса.
- **Песочница по умолчанию.** Агент читает только рабочий каталог и явно названные пути, сети у него нет.
- **Один интерфейс для всех агентов.** Модель, усилие, задание, JSON Schema ответа и таймаут задаются одинаково;
  драйвер переводит их во флаги своего CLI или в параметры сессии ACP.
- **Учёт расхода.** Токены по моделям, размер контекста, цена запуска и лимиты подписки.
- **Управляемый жизненный цикл.** Отмена контекста или таймаут завершают всю группу процессов агента; события
  запуска идут в ваш `*slog.Logger` и в ваш поток.
- **Этапы волнами по плану.** Этапы, их скиллы, модели и порядок описываются данными, а прогон волн с отменой
  соседей и ведущим этапом даёт `stages`.
- **Выбор профиля и failover.** Пакет `router` выбирает готовый экземпляр драйвера по графу маршрутов и остатку лимитов
  подписки и переключает профиль при `rate_limit`.
- **Параллельные запуски на общем кэше промпта.** Можно дождаться, когда модель начала отвечать первому запуску, и
  стартовать остальные на прогретом кэше.

## Установка

```bash
go get github.com/hakastein/smith
```

Нужны Linux или macOS, Go 1.26 и `claude`, `codex` или `agy` с выполненным входом либо программа агента с ACP на
stdio. Песочнице Claude Code в Linux нужны `bubblewrap` и `socat`.

| Драйвер | CLI | Связь с CLI |
|---|---|---|
| `claude` | Claude Code | поток `stream-json` |
| `codex` | Codex | поток `codex exec --json` |
| `antigravity` | Antigravity CLI (`agy`) | ACP: `agy acp` |
| `acp` | любой агент с ACP на stdio: `Settings.Bin` и `Settings.Args` | ACP |

`Settings.Args` идут перед аргументами, которые добавляет драйвер.

## Быстрый старт

```go
import (
	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	_ "github.com/hakastein/smith/drivers/codex"
)

codex := drivers.Get("codex")
d, err := codex.New(codex.Defaults, drivers.Setup{
	Env:      map[string]string{"PATH": os.Getenv("PATH"), "HOME": os.Getenv("HOME")},
	EnvOrder: []string{"PATH", "HOME"},
	Tmp:      tmp,    // здесь драйвер готовит каталоги запусков
	Logger:   logger, // nil — slog.Default()
})

t := agent.NewTelemetry("summary", nil, nil, dir, stream, logger)
out, err := d.Run(ctx, drivers.Args{
	Name:    "summary",
	Model:   "gpt-6.1-terra",
	Effort:  "low",
	Prompt:  "Опиши изменения в этом репозитории для пользователей.",
	Cwd:     repo,
	Schema:  "answer.schema.json",
	Timeout: 10 * time.Minute,
}, t)
if err != nil {
	t.Close()
	return err
}
t.Finish(out)
if !out.OK {
	return fmt.Errorf("агент не справился: %s", out.Reason) // auth, rate_limit, timeout, died, killed:<сигнал>, other
}
answer := out.Result.Text
```

`drivers.Gaps` до запуска сообщает, чего не хватает окружению: бинарника CLI или входа.

`Outcome` содержит `OK` и `Reason`, ответ `Result`, события `Events`, расход `Usage` по моделям, `ContextTokens`,
цену `Cost` (`nil`, если цена модели неизвестна) и команду `Resume` для продолжения сессии, если задан `SessionDir`.
Claude Code называет цену сам. У остальных драйверов цену по токенам считает smith по каталогу `Settings.Prices`;
модель не из каталога даёт `Cost == nil`. Каталог собирает пакет `prices` из справочника
[LiteLLM](https://github.com/BerriAI/litellm/blob/main/model_prices_and_context_window.json):

```go
data, err := prices.Fetch(ctx, http.DefaultClient, prices.LiteLLM) // или prices.Load("prices.json")
catalog, err := prices.Parse(data)
d, err := codex.New(drivers.Settings{Bin: "codex", Prices: catalog}, setup)
```

Запись в кэш на час — `Price.CacheWrite1h` и `Usage.CacheCreation1hInputTokens`. Лимиты подписки Antigravity — окна
квоты группы моделей запуска из `agy usage`.

`Args.Thinking` включает сводку размышлений модели: она приходит в `Block.Thinking` событий хода, без него размышлений
в потоке нет.

`Args.Subagents` разрешает агенту запускать субагентов, без него они выключены. Расход субагентов входит в `Usage` и
`Cost`, а `ContextTokens` и `Turns` — только самого агента. События субагента несут в `Event.Parent` ID вызова, которым
агент его запустил, записи лога — атрибут `subagent`. Codex не шлёт в поток ни запуск субагента, ни его события: видны
только вызовы агента вроде `wait`. Субагент Antigravity — тот же агент этапа с теми же инструментами. От субагента agy
шлёт в поток только вызовы с запросом прав — команды в `Sandbox.ReadOnlyCLI`; его тексты и прочие вызовы в поток не идут.
Расход субагентов Antigravity в `Usage` и `Cost` не входит: agy его не сообщает.

## Скиллы

Скиллы собираются в библиотеку из встроенной файловой системы и каталогов на диске, и каждый запуск получает только
перечисленные в `Args.Skills`:

```go
lib, err := skills.LoadLibrary(embedded, []string{"./skills"})
runSkills, err := lib.Materialize(tmp, []string{"changelog", "glossary"})
// drivers.Setup{RunSkills: runSkills, …}
out, err := d.Run(ctx, drivers.Args{ /* … */ Skills: []string{"changelog"}}, t)
```

## Команды агента

Команда агента — обработчик в вашем сервисе. Агент вызывает её как обычную программу; в песочнице у него только
тонкий клиент, который передаёт argv и рабочий каталог по Unix-сокету запуска и возвращает stdout, stderr и код
выхода.

```go
sock, err := broker.Listen([]string{"notes post"}, func(ctx context.Context, c broker.Call) broker.Reply {
	// c.Argv — ["notes", "post", ...], c.Cwd — каталог вызова
	return broker.Reply{Stdout: "записано\n"}
})
defer sock.Close()

out, err := d.Run(ctx, drivers.Args{ /* … */
	Allow:   []string{"notes post"},
	Socket:  sock.Path,
	Sandbox: drivers.Sandbox{Readable: []string{bin, filepath.Dir(exe)}},
}, t)
```

Клиент — бинарь вашего сервиса под именем команды в каталоге `Setup.StageBin` (ссылка или обёртка), который вызывает
`broker.Main(os.Args[0], os.Args[1:], os.Stdout, os.Stderr)`.

`Allow` — префиксы команд из слов, например `git log` или `notes post`. Драйвер разрешает их правилами своего CLI;
вызов команды брокера вне `Allow` отклоняется до обработчика. Сокет запуска лежит в собственном каталоге, и песочница
открывает его только этому запуску. `Close` даёт вызовам в работе 5 секунд, затем отменяет их контекст.

## Песочница

Нулевое значение `Args.Sandbox` — строгая песочница: агент читает рабочий каталог, `Sandbox.Readable`,
`Settings.Readable` драйвера, свои скиллы и каталог своего сокета; сети нет.

| | Claude Code | Codex | Antigravity |
|---|---|---|---|
| Файлы | Инструменты видят рабочий каталог и `--add-dir`; команды идут в песочнице ОС, где открыты только пути запуска и системные каталоги | Профиль прав `permissions.smith`: открыты минимальный набор системных путей, пути запуска и `HOME` запуска. Каталог установки codex нужно добавить в `Settings.Readable` | Песочница терминала agy: пути запуска только для чтения, `HOME` пользователя скрыт. `/tmp` песочницы — `/tmp` машины и открыт на запись |
| Сеть | Закрыта, команды вне песочницы запрещены | Закрыта прокси без разрешённых доменов, `web_search` выключен | Закрыта песочницей терминала; инструменты чтения URL и MCP запрещены |
| Настройки | Свой `CLAUDE_CONFIG_DIR` с копией входа из `.credentials.json`, в macOS без него — из Keychain; обновлённый за запуск токен возвращается туда, откуда взят | Общий `CODEX_HOME` ради обновления токена; его `config.toml`, правила и скиллы запуск не читает. Личный `AGENTS.md` пока читается | Свой `HOME` с копией входа; агент этапа `smith` с инструментами чтения и командами |

`Sandbox{ReadOnlyCLI: true}` ослабляет песочницу до режима CLI «только чтение»: агент читает любой путь, а команды из
`Allow` выполняются по правилам разрешений CLI, с сетью. У Antigravity запросы прав решает smith: команда из `Allow` без
операторов оболочки разрешается, прочее отклоняется.

Окружение запуска собирается по белому списку (`PATH`, `HOME`, `LANG`, `LC_*`, `TZ`, `TMPDIR`, `USER`, `SHELL`,
`TERM`, прокси, сертификаты, переменные входа CLI) с наложением `Settings.Env` и `Args.Env`. Переменная из
`Settings.Env` заменяет одноимённую из `Setup.Env`. Через `Settings.Env` можно задать вход отдельного экземпляра
драйвера (`CLAUDE_CONFIG_DIR` и переменные авторизации для `claude`, `CODEX_HOME` и переменные авторизации для `codex`,
`HOME` для `antigravity`): если `Settings.Env` задаёт хоть одну переменную входа драйвера, переменные входа из
`Setup.Env` не наследуются. Переменные вида `*_TOKEN`, `*_KEY`, `*_SECRET`, `*_PASSWORD` вымарываются из сохранённых
сессий; для своего лога используйте `redact.Secrets`.

CLI запускается без самообновления: его версию задаёт окружение.

## Агенты по ACP

Драйвер `acp` запускает `Settings.Bin` с `Settings.Args` как сервер ACP на stdio. Песочница, настройки, инструкции
проекта и субагенты у такого агента — его собственные; скиллы драйвер не выдаёт, и запуск с `Args.Skills` — ошибка.

```go
d, err := drivers.Get("acp").New(drivers.Settings{Bin: "agy", Args: []string{"acp"}}, setup)
```

- Модель и усилие — параметры сессии `model` и `thought_level`. Модель вида `база-уровень`, которой нет среди моделей
  агента, уходит базой и уровнем.
- `SystemPromptFile` дописывается к системному промпту через `systemPrompt` сессии.
- Запросы прав решает smith: чтение и поиск разрешены, команда — если она из `Allow` и без операторов оболочки, прочее
  отклоняется.
- JSON Schema ответа проверяет smith: схема идёт в задание, ответ сверяется с ней, и агент получает до трёх попыток.
- Цена — из `usage_update` агента в долларах, без неё — по токенам и ценам моделей.
- Если ход кончился без итогового ответа, smith один раз просит агента продолжить.

## Параллельные запуски

Кэш промпта, записанный одним запросом, становится доступен другим, когда модель начинает отвечать.
`Telemetry.Responding()` закрывается в этот момент или по завершении запуска, если до ответа дело не дошло:

```go
g, ctx := errgroup.WithContext(ctx)
first := agent.NewTelemetry(tasks[0].Name, nil, nil, dir, streams[0], logger)
g.Go(func() error { return run(ctx, tasks[0], first) })
<-first.Responding()
for i, task := range tasks[1:] {
	g.Go(func() error { return run(ctx, task, agent.NewTelemetry(task.Name, nil, nil, dir, streams[i+1], logger)) })
}
err := g.Wait()
```

Общий префикс дают одинаковые `SystemPromptFile` и начало `Prompt`.

## Этапы волнами

`stages.Plan` описывает этапы данными: волны по порядку, в волне — этапы, которые идут одновременно, у этапа — скиллы,
ступень на лестнице моделей драйвера и команды агента. У типов есть теги `json` и `yaml`; файл плана читает
потребитель.

```yaml
driver: codex
levels:
  codex:
    - {model: example-small, effort: low}
    - {model: example-large, effort: medium}
waves:
  - lead: true
    stages:
      - {name: search-docs, level: 1, skills: {always: [searching-docs]}}
      - {name: search-code, level: 2, skills: {always: [searching-code]}, allow: [rg]}
  - stages:
      - {name: answer, level: 2, skills: {always: [writing-answers]}}
```

`stages.Run` проходит волны, а работу этапа делает `Hooks.Run` потребителя; `ds` — драйверы из `drivers.New`:

```go
if err := plan.Check(); err != nil {
	return err
}
results, err := stages.Run(ctx, plan, stages.Hooks[string]{
	Run: func(ctx context.Context, s stages.Stage, done map[string]string, ready func()) (string, error) {
		t := agent.NewTelemetry(s.Name, nil, nil, dir, stream, logger)
		go func() { <-t.Responding(); ready() }()
		l := plan.LevelOf(s)
		out, err := ds[plan.DriverOf(s)].Run(ctx, drivers.Args{Name: s.Name, Model: l.Model, Effort: l.Effort,
			Prompt: task(s, done), Skills: append(s.Skills.Always, s.Skills.OnDemand...), Allow: s.Allow}, t)
		// …
	},
})
```

Ошибка этапа отменяет этапы волны после него: `context.Cause` их контекста — `*stages.Canceled`. Этапы до него доходят
до конца, и `Run` отдаёт `*stages.Failed` первого по порядку этапа с ошибкой. `Hooks.Skip` пропускает этап по
результатам прошлых волн, `Hooks.Redo` повторяет его после волны, когда результаты соседей меняют его вход. С
`lead: true` остальные этапы волны начинаются, когда первый позвал `ready` или закончился.

## Журналы сессий

Пакеты `claude`, `codex` и `antigravity` умеют читать журнал сессии своего CLI:

```go
events, offset, err := claude.Session(path, 0, catalog)
```

`Session` возвращает события журнала и смещение, с которого чтение можно продолжить, когда журнал допишется.

У каждого события есть время. Сообщение пользователя приходит в `Event.Prompt`, а запуск субагента — в
`Event.Subagent`, это путь к журналу субагента.

Claude Code записывает один ответ модели несколькими строками, поэтому ход может прийти несколькими событиями с
одинаковым `MessageID`.

Журнал Antigravity не хранит запись в кэш и токены рассуждения.

## Лимиты подписки

Пакеты `claude`, `codex` и `antigravity` спрашивают у своего CLI окна подписки его входа сейчас:

```go
limits, err := claude.Limits(ctx, drivers.Settings{Bin: "claude"}, nil, model)
```

Окна называются `five_hour` и `seven_day`; у Claude Code к ним добавляются недельные окна отдельных моделей. Claude Code
отвечает на control-запрос `get_usage`, codex — на `account/rateLimits/read` у `app-server`, agy — командой `usage`;
промпта нет, токены не тратятся. У agy окна свои для моделей Gemini и остальных: группу выбирает `model`.
С пустым `model` agy отдаёт окна всех квот: `gemini_five_hour`, `gemini_seven_day`, `claude_gpt_five_hour`,
`claude_gpt_seven_day`.

У экземпляра `drivers.Driver` окна его входа (с `Settings.Env` экземпляра) отдаёт `d.Limits(ctx, model)`. У драйвера
без квот подписки (`acp`) метод возвращает `nil` без ошибки.

## Проверка моделей

Пакеты `claude`, `codex` и `antigravity` до запуска агента спрашивают у своего CLI, примет ли он модель с усилием под
текущим входом:

```go
models := []drivers.Model{
	{Name: "opus", Effort: "xhigh"},
	{Name: "claude-opus-4-5"}, // без Effort — усилие по умолчанию
}
checks, err := claude.CheckModels(ctx, drivers.Settings{Bin: "claude"}, nil, models)
if err != nil {
	return err
}
for i, c := range checks {
	switch c.Refused {
	case drivers.RefusedModel:
		fmt.Printf("модели %s нет, есть %v\n", models[i].Name, c.Offered)
	case drivers.RefusedEffort:
		fmt.Printf("у модели %s нет усилия %s, есть %v\n", models[i].Name, models[i].Effort, c.Offered)
	}
}
```

Ответы идут в порядке `models`. Если CLI принял модель, `Refused` пуст. Если нет, `Refused` называет, что именно не
принято, а `Offered` — что CLI предлагает взамен: другие модели или усилия этой модели. При отказе в усилии пустой
`Offered` значит, что у модели нет усилий, и её нужно запускать без `Effort`.

`CheckModels` запускает CLI один раз на все модели. Промпта нет, токены не тратятся, настройки пользователя не меняются.
Из `Settings` берутся только `Bin` и `Args`, поэтому переменные входа из `Settings.Env` нужно передать в `env`; `nil` —
окружение процесса.

- **Claude Code** получает control-запрос `set_model` на каждое имя, поэтому принимает и псевдонимы, и модели, которых
  нет в его списке. Усилие проверяется, только если CLI называет усилия этой модели; иначе проверяется одно имя.
- **Codex** отдаёт каталог моделей на `model/list` у `app-server`. Скрытые модели каталога принимаются, но в `Offered`
  не попадают.
- **Antigravity** печатает список командой `agy models`. Усилие можно задать отдельно (`gemini-4-neon` и `high`) или в
  полном ID (`gemini-4-neon-high`).

Ошибка возвращается, если CLI не запустился, не ответил за минуту или в нём нет входа; ответов тогда нет ни по одной
модели. Ошибку дают и два случая, в которых CLI работает:

- Claude Code не проверил одну из моделей. Например, её запрещает организация, или CLI не разобрал имя вроде
  `claude opus`. Текст ошибки называет эту модель.
- Codex входит только по `CODEX_API_KEY` из окружения или настроен на собственного провайдера. `app-server` не видит
  такого ключа, а вместо моделей провайдера отдаёт встроенный каталог OpenAI.

`CheckModels` передаёт ответ CLI, а не пробует запуск. Claude Code принимает псевдоним вроде `opus` и с отозванным
входом, а модель с усилием, которого нет в `Offered`, Claude Code и Codex иногда всё же запускают.

## Роутер профилей

Пакет `router` выбирает экземпляр `drivers.Driver` под запуск по графу из листовых профилей, пулов `Fallback` и
`Balance`, а также корневых маршрутов `Parallel`:

```go
g, err := router.Compile([]router.Node{
	{Name: "claude-a", Type: "claude", Settings: claudeA, MinRemaining: 20},
	{Name: "claude-b", Type: "claude", Settings: claudeB, MinRemaining: 20},
	{Name: "codex-a", Type: "codex", Settings: codexA, MinRemaining: 10},
	{Name: "codex-b", Type: "codex", Settings: codexB, MinRemaining: 10},
	{Name: "claude-pool", Type: router.Balance, Candidates: []string{"claude-a", "claude-b"}, Scope: router.ScopeRun},
	{Name: "codex-pool", Type: router.Balance, Candidates: []string{"codex-a", "codex-b"}, Scope: router.ScopeRun},
	{Name: "single", Type: router.Fallback, Candidates: []string{"claude-pool", "codex-pool"}},
	{Name: "both", Type: router.Parallel, Candidates: []string{"claude-pool", "codex-pool"}, Require: router.RequireAll},
}, factories)
ready := g.Check(ctx, []string{"single", "both"}, env)
r, err := router.New(g, ready, setup, time.Now)

// Одиночный маршрут:
out, err := r.Run(ctx, "single", modelFor, func(p router.Profile) (*agent.Outcome, error) {
	return p.Driver.Run(ctx, argsFor(p), telemetry)
})

// Параллельный маршрут: ветки запускаются отдельными вызовами Run.
if branches, req, ok := g.Branches("both"); ok {
	_ = req // RequireAny или RequireAll
	for _, branch := range branches {
		go r.Run(ctx, branch, modelFor, attemptFor(branch))
	}
}
```

- `Compile` проверяет граф без ввода-вывода: циклы, неизвестные узлы и типы, дубликаты, пороги `MinRemaining` в
  `0..100`, область закрепления `ScopeRun`/`ScopeStage`, условие `RequireAny`/`RequireAll`, запрет композитов внутри
  `Balance` и запрет вложенного `Parallel`. `Graph.Leaves` возвращает уникальные листья маршрута в порядке обхода;
  `Graph.Branches` раскрывает `Parallel` в имена веток и `Require`.
- `Graph.Check` проверяет готовность достижимых листьев по одному разу (объединяя `Node.Gaps` и `Factory.Gaps`). Узлы
  `Fallback`, `Balance` и `Parallel` с `RequireAny` готовы, если готов хотя бы один кандидат (пробелы остальных уходят
  в предупреждения `Readiness.Route`); `Parallel` с `RequireAll` требует готовности всех веток.
- `New` создаёт экземпляры только готовых листьев. Лимиты опрашиваются по паре `(лист, модель)` один раз до сброса
  окна или срока исчерпания и обновляются из `Outcome.Limits`: `Fallback` опрашивает кандидатов лениво до первого
  доступного, `Balance` опрашивает всех готовых кандидатов узла параллельно и выбирает наибольший остаток (при
  равенстве — в порядке конфига; кандидаты с неизвестным остатком идут за известными).
- При исходе `rate_limit` `Run` помечает пару исчерпанной и повторяет попытку на следующем доступном листе; при прочих
  исходах и ошибках `attempt` повтора нет. Вызов `Run` на маршруте `Parallel` возвращает `ErrParallelRoute`.

## Разработка

```bash
make go   # gofmt, go vet, тесты
```

Устройство пакетов — [ADR 1](docs/adr/0001-packages-and-api.md), план этапов — [ADR 2](docs/adr/0002-stage-plans.md),
драйверы на ACP — [ADR 3](docs/adr/0003-acp-drivers.md), роутер профилей — [ADR 4](docs/adr/0004-router.md).

## Лицензия

[MIT](LICENSE)
