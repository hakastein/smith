// Package router выбирает экземпляр драйвера под запуск по графу профилей, их готовности и остатку лимитов
// подписки, и переключает профиль при отказе по rate_limit.
package router

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/hakastein/smith/drivers"
)

// Fallback — тип композитного узла, выбирающего первый доступный кандидат в порядке списка Candidates.
const Fallback = "fallback"

// Scope задаёт область закрепления выбранного кандидата композитного узла.
type Scope string

const (
	// ScopeRun закрепляет выбранного кандидата узла до тех пор, пока он доступен.
	ScopeRun Scope = "run"
	// ScopeStage пересчитывает выбор заново на каждом Run.
	ScopeStage Scope = "stage"
)

var (
	// ErrUnknownNode — ссылка на узел, которого нет в графе, или пустое имя узла.
	ErrUnknownNode = errors.New("неизвестный узел")
	// ErrUnknownType — неизвестный тип узла или зарезервированное имя в Factories.
	ErrUnknownType = errors.New("неизвестный тип узла")
	// ErrDuplicate — повторяющееся имя узла или повторяющийся кандидат в одном узле.
	ErrDuplicate = errors.New("дубликат")
	// ErrCycle — цикл в графе узлов.
	ErrCycle = errors.New("цикл в графе")
	// ErrNoCandidates — композитный узел без кандидатов.
	ErrNoCandidates = errors.New("нет кандидатов")
	// ErrMinRemaining — порог остатка вне 0..100 или задан у композитного узла.
	ErrMinRemaining = errors.New("некорректный порог остатка")
	// ErrScope — неизвестная область закрепления или задана у листа.
	ErrScope = errors.New("некорректная область закрепления")
	// ErrLeafFields — у листа заданы поля композита или у композита заданы поля листа.
	ErrLeafFields = errors.New("несовместимые поля узла")
)

// Node — узел графа. Лист — экземпляр драйвера Type из Factories; композит — стратегия над Candidates.
type Node struct {
	Name string
	Type string // имя драйвера из Factories или Fallback
	// лист
	Settings     drivers.Settings
	MinRemaining float64 // 0..100, процент остатка, ниже которого лист не выбирается
	// Gaps — пробелы листа, известные потребителю до проверки; Check добавляет их к пробелам Factory.Gaps.
	Gaps []drivers.Gap
	// композит
	Candidates []string
	Scope      Scope // "" — ScopeRun
}

// Factories — драйверы, которые может назвать лист: имя → Factory.
type Factories map[string]drivers.Factory

// Graph — проверенный неизменяемый граф профилей и композитных маршрутов.
type Graph struct {
	nodes     map[string]compiledNode
	order     []string // порядок узлов из Compile
	leafOrder []string // порядок листьев из Compile
	factories Factories
}

type compiledNode struct {
	name         string
	typ          string
	composite    bool
	settings     drivers.Settings
	minRemaining float64
	gaps         []drivers.Gap
	candidates   []string
	scope        Scope
}

// Compile проверяет граф и возвращает его неизменяемую форму. Ввода-вывода нет.
func Compile(nodes []Node, f Factories) (*Graph, error) {
	if _, reserved := f[Fallback]; reserved {
		return nil, fmt.Errorf("тип %q зарезервирован: %w", Fallback, ErrUnknownType)
	}

	g := &Graph{
		nodes:     make(map[string]compiledNode, len(nodes)),
		order:     make([]string, 0, len(nodes)),
		factories: maps.Clone(f),
	}

	for _, n := range nodes {
		if n.Name == "" {
			return nil, fmt.Errorf("пустое имя узла: %w", ErrUnknownNode)
		}
		if _, dup := g.nodes[n.Name]; dup {
			return nil, fmt.Errorf("узел %q: %w", n.Name, ErrDuplicate)
		}

		cn, err := compileNode(n, g.factories)
		if err != nil {
			return nil, err
		}
		g.nodes[n.Name] = cn
		g.order = append(g.order, n.Name)
		if !cn.composite {
			g.leafOrder = append(g.leafOrder, n.Name)
		}
	}

	for _, name := range g.order {
		cn := g.nodes[name]
		if !cn.composite {
			continue
		}
		for _, cand := range cn.candidates {
			if _, ok := g.nodes[cand]; !ok {
				return nil, fmt.Errorf("узел %q ссылается на %q: %w", name, cand, ErrUnknownNode)
			}
		}
	}

	if err := checkCycles(g); err != nil {
		return nil, err
	}

	return g, nil
}

func compileNode(n Node, f Factories) (compiledNode, error) {
	if n.Type == Fallback {
		if len(n.Candidates) == 0 {
			return compiledNode{}, fmt.Errorf("узел %q: %w", n.Name, ErrNoCandidates)
		}
		if n.MinRemaining != 0 || math.IsNaN(n.MinRemaining) {
			return compiledNode{}, fmt.Errorf("узел %q: %w", n.Name, ErrMinRemaining)
		}
		if hasSettings(n.Settings) || len(n.Gaps) > 0 {
			return compiledNode{}, fmt.Errorf("узел %q: %w", n.Name, ErrLeafFields)
		}
		scope := n.Scope
		if scope == "" {
			scope = ScopeRun
		} else if scope != ScopeRun && scope != ScopeStage {
			return compiledNode{}, fmt.Errorf("узел %q: %w", n.Name, ErrScope)
		}
		seen := make(map[string]struct{}, len(n.Candidates))
		for _, c := range n.Candidates {
			if c == "" {
				return compiledNode{}, fmt.Errorf("узел %q: %w", n.Name, ErrUnknownNode)
			}
			if _, dup := seen[c]; dup {
				return compiledNode{}, fmt.Errorf("узел %q, кандидат %q: %w", n.Name, c, ErrDuplicate)
			}
			seen[c] = struct{}{}
		}
		return compiledNode{
			name:       n.Name,
			typ:        n.Type,
			composite:  true,
			candidates: slices.Clone(n.Candidates),
			scope:      scope,
		}, nil
	}

	if _, ok := f[n.Type]; !ok {
		return compiledNode{}, fmt.Errorf("узел %q, тип %q: %w", n.Name, n.Type, ErrUnknownType)
	}
	if len(n.Candidates) > 0 {
		return compiledNode{}, fmt.Errorf("узел %q: %w", n.Name, ErrLeafFields)
	}
	if n.Scope != "" {
		return compiledNode{}, fmt.Errorf("узел %q: %w", n.Name, ErrScope)
	}
	if math.IsNaN(n.MinRemaining) || n.MinRemaining < 0 || n.MinRemaining > 100 {
		return compiledNode{}, fmt.Errorf("узел %q: %w", n.Name, ErrMinRemaining)
	}

	return compiledNode{
		name:         n.Name,
		typ:          n.Type,
		settings:     cloneSettings(n.Settings),
		minRemaining: n.MinRemaining,
		gaps:         slices.Clone(n.Gaps),
	}, nil
}

func hasSettings(s drivers.Settings) bool {
	return s.Bin != "" || len(s.Args) > 0 || len(s.Env) > 0 || len(s.Readable) > 0 || len(s.Prices) > 0
}

func cloneSettings(s drivers.Settings) drivers.Settings {
	return drivers.Settings{
		Bin:      s.Bin,
		Args:     slices.Clone(s.Args),
		Env:      slices.Clone(s.Env),
		Readable: slices.Clone(s.Readable),
		Prices:   maps.Clone(s.Prices),
	}
}

func checkCycles(g *Graph) error {
	const (
		unvisited = iota
		visiting
		visited
	)
	color := make(map[string]int, len(g.nodes))
	var dfs func(name string) error
	dfs = func(name string) error {
		color[name] = visiting
		cn := g.nodes[name]
		for _, cand := range cn.candidates {
			switch color[cand] {
			case visiting:
				return fmt.Errorf("узел %q → %q: %w", name, cand, ErrCycle)
			case unvisited:
				if err := dfs(cand); err != nil {
					return err
				}
			}
		}
		color[name] = visited
		return nil
	}
	for _, name := range g.order {
		if color[name] == unvisited {
			if err := dfs(name); err != nil {
				return err
			}
		}
	}
	return nil
}

// Leaves — листья, достижимые из узла route, в порядке обхода кандидатов, без повторов; route-лист — он сам.
// Неизвестный route — nil.
func (g *Graph) Leaves(route string) []string {
	if _, ok := g.nodes[route]; !ok {
		return nil
	}
	visited := make(map[string]bool)
	var out []string
	var walk func(name string)
	walk = func(name string) {
		if visited[name] {
			return
		}
		visited[name] = true
		cn := g.nodes[name]
		if !cn.composite {
			out = append(out, name)
			return
		}
		for _, cand := range cn.candidates {
			walk(cand)
		}
	}
	walk(route)
	return out
}
