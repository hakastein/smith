// Package stages — этапы потребителя волнами: план с лестницей моделей драйверов и прогон волн.
package stages

import (
	"errors"
	"fmt"
	"regexp"
)

// Level — ступень лестницы драйвера: модель и усилие.
type Level struct {
	Model  string `json:"model" yaml:"model"`
	Effort string `json:"effort" yaml:"effort"`
}

// Skills — скиллы этапа: Always задание велит загрузить до начала работы, OnDemand агенту доступны, и он берёт их сам
// по описанию.
type Skills struct {
	Always   []string `json:"always,omitempty" yaml:"always,omitempty"`
	OnDemand []string `json:"onDemand,omitempty" yaml:"onDemand,omitempty"`
}

// Stage — этап плана.
type Stage struct {
	// Name — имя этапа, уникальное в плане: [a-z][a-z0-9-]*.
	Name string `json:"name" yaml:"name"`
	// Title — название этапа для людей; пусто — Name.
	Title string `json:"title,omitempty" yaml:"title,omitempty"`
	// Driver — драйвер этапа; пусто — драйвер плана.
	Driver string `json:"driver,omitempty" yaml:"driver,omitempty"`
	// Level — ступень лестницы драйвера этапа, с 1.
	Level  int    `json:"level" yaml:"level"`
	Skills Skills `json:"skills,omitempty" yaml:"skills,omitempty"`
	// Allow — команды агента этапа: префиксы из слов (drivers.Args.Allow).
	Allow []string `json:"allow,omitempty" yaml:"allow,omitempty"`
}

// Wave — этапы, которые идут одновременно. Lead — первый этап волны ведущий: остальные начинаются, когда модель
// начала ему отвечать, и пишут промпт поверх кэша, который он прогрел.
type Wave struct {
	Lead   bool    `json:"lead,omitempty" yaml:"lead,omitempty"`
	Stages []Stage `json:"stages" yaml:"stages"`
}

// Plan — этапы волнами: волна начинается, когда закончилась предыдущая. Driver — драйвер этапов без своего, Levels —
// лестница каждого драйвера.
type Plan struct {
	Driver string             `json:"driver" yaml:"driver"`
	Levels map[string][]Level `json:"levels" yaml:"levels"`
	Waves  []Wave             `json:"waves" yaml:"waves"`
}

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// Check — ошибки плана: волна без этапов, имя этапа не по форме или повторено, драйвер без лестницы, ступень вне
// лестницы, ступень без модели или усилия.
func (p Plan) Check() error {
	var errs []error
	for name, levels := range p.Levels {
		for i, l := range levels {
			if l.Model == "" || l.Effort == "" {
				errs = append(errs, fmt.Errorf("levels.%s[%d]: нужны model и effort", name, i))
			}
		}
	}
	seen := map[string]bool{}
	for i, w := range p.Waves {
		if len(w.Stages) == 0 {
			errs = append(errs, fmt.Errorf("waves[%d]: волна без этапов", i))
		}
		for _, s := range w.Stages {
			switch {
			case !nameRe.MatchString(s.Name):
				errs = append(errs, fmt.Errorf("этап %q: имя не по форме [a-z][a-z0-9-]*", s.Name))
			case seen[s.Name]:
				errs = append(errs, fmt.Errorf("этап %s повторён", s.Name))
			}
			seen[s.Name] = true
			driver := p.DriverOf(s)
			levels, ok := p.Levels[driver]
			switch {
			case driver == "":
				errs = append(errs, fmt.Errorf("этап %s: драйвер не задан ни у этапа, ни у плана", s.Name))
			case !ok:
				errs = append(errs, fmt.Errorf("этап %s: у драйвера %s нет лестницы", s.Name, driver))
			case s.Level < 1 || s.Level > len(levels):
				errs = append(errs, fmt.Errorf("этап %s: ступень %d вне лестницы %s из %d", s.Name, s.Level, driver, len(levels)))
			}
		}
	}
	return errors.Join(errs...)
}

// DriverOf — драйвер этапа s: свой или драйвер плана.
func (p Plan) DriverOf(s Stage) string {
	if s.Driver != "" {
		return s.Driver
	}
	return p.Driver
}

// LevelOf — модель и усилие этапа s по лестнице его драйвера; план прошёл Check.
func (p Plan) LevelOf(s Stage) Level { return p.Levels[p.DriverOf(s)][s.Level-1] }

// Stages — этапы плана по порядку волн.
func (p Plan) Stages() []Stage {
	var out []Stage
	for _, w := range p.Waves {
		out = append(out, w.Stages...)
	}
	return out
}

// TitleOf — название этапа s для людей.
func TitleOf(s Stage) string {
	if s.Title != "" {
		return s.Title
	}
	return s.Name
}
