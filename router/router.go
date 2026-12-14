package router

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
)

// Profile — лист, выбранный под попытку.
type Profile struct {
	Name   string // имя листа в графе
	Type   string // тип драйвера из Factories
	Driver drivers.Driver
}

// Router — роутер прогона: хранит экземпляры готовых листьев, состояние лимитов и закрепления композитных узлов.
type Router struct {
	graph   *Graph
	drivers map[string]drivers.Driver
	now     func() time.Time
	log     *slog.Logger

	mu     sync.Mutex
	pairs  map[pairKey]*pairState
	pinned map[string]string // имя композитного узла → закреплённый кандидат
}

type pairKey struct {
	leaf  string
	model string
}

type pairState struct {
	probed         bool
	probedAt       int64
	limits         *agent.Limits
	exhausted      bool
	exhaustedUntil *int64 // nil при exhausted == true означает исчерпание до конца роутера
	probing        bool
	probeDone      chan struct{}
}

// New — роутер прогона: экземпляры готовых листьев (Factory.New с setup) и их состояние лимитов.
func New(g *Graph, ready *Readiness, setup drivers.Setup, now func() time.Time) (*Router, error) {
	if g == nil {
		return nil, errors.New("граф не задан")
	}
	if ready == nil {
		return nil, errors.New("результат проверки готовности не задан")
	}
	if ready.graph != g {
		return nil, errors.New("результат проверки готовности относится к другому графу")
	}
	if now == nil {
		return nil, errors.New("часы не заданы")
	}

	logger := setup.Logger
	if logger == nil {
		logger = slog.Default()
	}

	ds := make(map[string]drivers.Driver, len(g.leafOrder))
	for _, name := range g.leafOrder {
		if !ready.isLeafReady(name) {
			continue
		}
		cn := g.nodes[name]
		f := g.factories[cn.typ]
		if f.New == nil {
			return nil, fmt.Errorf("профиль %q: конструктор драйвера %q не задан", name, cn.typ)
		}
		d, err := f.New(cn.settings, setup)
		if err != nil {
			return nil, fmt.Errorf("профиль %q: %w", name, err)
		}
		ds[name] = d
	}

	return &Router{
		graph:   g,
		drivers: ds,
		now:     now,
		log:     logger,
		pairs:   make(map[pairKey]*pairState),
		pinned:  make(map[string]string),
	}, nil
}

// Run — запуск на маршруте route. model называет модель, которой attempt запустит профиль: по ней роутер
// спрашивает Driver.Limits и ведёт лимиты листа. attempt собирает Args под профиль и запускает драйвер; на исходе
// rate_limit Run зовёт attempt снова со следующим доступным листом. Ошибка attempt прекращает Run без повтора.
func (r *Router) Run(
	ctx context.Context,
	route string,
	model func(Profile) string,
	attempt func(Profile) (*agent.Outcome, error),
) (*agent.Outcome, error) {
	cn, ok := r.graph.nodes[route]
	if !ok {
		return nil, fmt.Errorf("маршрут %q: %w", route, ErrUnknownNode)
	}
	if cn.typ == Parallel {
		return nil, fmt.Errorf("маршрут %q: %w", route, ErrParallelRoute)
	}
	if model == nil {
		return nil, errors.New("функция выбора модели не задана")
	}
	if attempt == nil {
		return nil, errors.New("обработчик попытки не задан")
	}

	// Кэш модели по имени листа в пределах одного Run, чтобы model вызывалась не чаще раза на лист.
	models := make(map[string]string)
	modelOf := func(p Profile) string {
		if m, ok := models[p.Name]; ok {
			return m
		}
		m := model(p)
		models[p.Name] = m
		return m
	}

	tried := make(map[string]bool)
	var lastOutcome *agent.Outcome

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		prof, ok, err := r.selectNode(ctx, route, modelOf, tried)
		if err != nil {
			return nil, err
		}
		if !ok {
			nearest := r.nearestReset(route, modelOf)
			r.log.Warn("маршрут исчерпан", "route", route)
			if lastOutcome != nil {
				out := *lastOutcome
				out.ResetsAt = nearest
				return &out, nil
			}
			return &agent.Outcome{
				OK:       false,
				Reason:   "rate_limit",
				ResetsAt: nearest,
			}, nil
		}

		tried[prof.Name] = true
		m := modelOf(prof)
		r.log.Info("выбран профиль", "route", route, "leaf", prof.Name, "model", m)

		out, err := attempt(prof)
		if err != nil {
			return nil, err
		}
		if out == nil {
			return nil, errors.New("попытка вернула пустой исход")
		}

		r.recordOutcome(prof.Name, m, out)

		if out.Reason != "rate_limit" {
			return out, nil
		}

		lastOutcome = out
		r.log.Info("переключение профиля", "route", route, "leaf", prof.Name, "model", m)
	}
}

func (r *Router) selectNode(
	ctx context.Context,
	name string,
	modelOf func(Profile) string,
	tried map[string]bool,
) (Profile, bool, error) {
	cn := r.graph.nodes[name]
	if !cn.composite {
		return r.selectLeaf(ctx, cn, modelOf, tried)
	}
	return r.selectPool(ctx, cn, modelOf, tried)
}

func (r *Router) selectLeaf(
	ctx context.Context,
	cn compiledNode,
	modelOf func(Profile) string,
	tried map[string]bool,
) (Profile, bool, error) {
	if tried[cn.name] {
		return Profile{}, false, nil
	}
	d, ready := r.drivers[cn.name]
	if !ready {
		return Profile{}, false, nil
	}
	prof := Profile{Name: cn.name, Type: cn.typ, Driver: d}
	m := modelOf(prof)

	if err := r.ensureProbed(ctx, prof, m); err != nil {
		return Profile{}, false, err
	}

	r.mu.Lock()
	avail := r.isPairAvailableLocked(cn, m, r.now().Unix())
	r.mu.Unlock()
	if !avail {
		return Profile{}, false, nil
	}
	return prof, true, nil
}

// selectPool выбирает доступный лист из композитного узла по порядку orderCandidates и ведёт закрепление ScopeRun.
func (r *Router) selectPool(
	ctx context.Context,
	cn compiledNode,
	modelOf func(Profile) string,
	tried map[string]bool,
) (Profile, bool, error) {
	var pinned string
	if cn.scope == ScopeRun {
		r.mu.Lock()
		pinned = r.pinned[cn.name]
		r.mu.Unlock()
		if pinned != "" {
			prof, ok, err := r.selectNode(ctx, pinned, modelOf, tried)
			if err != nil {
				return Profile{}, false, err
			}
			if ok {
				return prof, true, nil
			}
		}
	}

	cands, err := r.orderCandidates(ctx, cn, modelOf)
	if err != nil {
		return Profile{}, false, err
	}
	for _, cand := range cands {
		if cand == pinned {
			continue
		}
		prof, ok, err := r.selectNode(ctx, cand, modelOf, tried)
		if err != nil {
			return Profile{}, false, err
		}
		if ok {
			if cn.scope == ScopeRun {
				r.mu.Lock()
				if r.pinned[cn.name] == pinned {
					r.pinned[cn.name] = cand
				}
				r.mu.Unlock()
				r.log.Debug("закреплён кандидат", "node", cn.name, "leaf", prof.Name)
			}
			return prof, true, nil
		}
	}
	return Profile{}, false, nil
}

// orderCandidates возвращает кандидатов композитного узла в порядке выбора.
func (r *Router) orderCandidates(
	ctx context.Context,
	cn compiledNode,
	modelOf func(Profile) string,
) ([]string, error) {
	if cn.typ != Balance {
		return cn.candidates, nil
	}
	return r.orderBalance(ctx, cn, modelOf)
}

// orderBalance опрашивает готовых кандидатов balance параллельно и возвращает доступных:
// сначала с известным остатком по убыванию (при равенстве — порядок конфига), затем с неизвестным.
func (r *Router) orderBalance(
	ctx context.Context,
	cn compiledNode,
	modelOf func(Profile) string,
) ([]string, error) {
	type target struct {
		leaf  compiledNode
		prof  Profile
		model string
	}
	targets := make([]target, 0, len(cn.candidates))
	for _, cand := range cn.candidates {
		d, ready := r.drivers[cand]
		if !ready {
			continue
		}
		leaf := r.graph.nodes[cand]
		prof := Profile{Name: cand, Type: leaf.typ, Driver: d}
		targets = append(targets, target{leaf: leaf, prof: prof, model: modelOf(prof)})
	}
	if len(targets) == 0 {
		return nil, nil
	}

	errs := make([]error, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		wg.Add(1)
		go func(i int, t target) {
			defer wg.Done()
			errs[i] = r.ensureProbed(ctx, t.prof, t.model)
		}(i, t)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}

	type ranked struct {
		name  string
		rem   float64
		known bool
	}

	r.mu.Lock()
	nowUnix := r.now().Unix()
	list := make([]ranked, 0, len(targets))
	for _, t := range targets {
		if !r.isPairAvailableLocked(t.leaf, t.model, nowUnix) {
			continue
		}
		var rem float64
		var known bool
		if ps := r.pairs[pairKey{leaf: t.leaf.name, model: t.model}]; ps != nil {
			rem, known, _ = remaining(ps.limits)
		}
		list = append(list, ranked{name: t.leaf.name, rem: rem, known: known})
	}
	r.mu.Unlock()

	slices.SortStableFunc(list, func(a, b ranked) int {
		if a.known != b.known {
			if a.known {
				return -1
			}
			return 1
		}
		if !a.known {
			return 0
		}
		return cmp.Compare(b.rem, a.rem)
	})

	out := make([]string, len(list))
	for i, item := range list {
		out[i] = item.name
	}
	return out, nil
}

func (r *Router) ensureProbed(ctx context.Context, prof Profile, model string) error {
	key := pairKey{leaf: prof.Name, model: model}
	for {
		r.mu.Lock()
		ps := r.pairLocked(key)
		nowUnix := r.now().Unix()

		if ps.probing {
			done := ps.probeDone
			r.mu.Unlock()
			select {
			case <-done:
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}

		if !needsProbe(ps, nowUnix) {
			r.mu.Unlock()
			return nil
		}

		ps.probing = true
		done := make(chan struct{})
		ps.probeDone = done
		r.mu.Unlock()

		limits, err := prof.Driver.Limits(ctx, model)
		ctxErr := ctx.Err()

		r.mu.Lock()
		ps.probing = false
		ps.probeDone = nil
		if ctxErr != nil {
			close(done)
			r.mu.Unlock()
			return ctxErr
		}
		ps.probed = true
		ps.probedAt = r.now().Unix()
		ps.exhausted = false
		ps.exhaustedUntil = nil
		if err != nil {
			ps.limits = nil
		} else {
			ps.limits = cloneLimits(limits)
		}
		close(done)
		r.mu.Unlock()

		if err != nil {
			r.log.Warn("опрос лимитов не удался", "leaf", prof.Name, "model", model, "err", err)
		} else {
			rem, known, _ := remaining(limits)
			r.log.Info("опрос лимитов", "leaf", prof.Name, "model", model, "known", known, "remaining", rem)
		}
		return nil
	}
}

func needsProbe(ps *pairState, nowUnix int64) bool {
	if !ps.probed {
		return true
	}
	if ps.exhausted {
		if ps.exhaustedUntil == nil {
			return false
		}
		return nowUnix >= *ps.exhaustedUntil
	}
	if reset, ok := earliestWindowReset(ps.limits); ok && reset > ps.probedAt && nowUnix >= reset {
		return true
	}
	return false
}

func (r *Router) isPairAvailableLocked(cn compiledNode, model string, nowUnix int64) bool {
	ps := r.pairs[pairKey{leaf: cn.name, model: model}]
	if ps == nil {
		return true
	}
	if ps.exhausted {
		if ps.exhaustedUntil == nil || nowUnix < *ps.exhaustedUntil {
			return false
		}
	}
	rem, known, rejected := remaining(ps.limits)
	if rejected {
		return false
	}
	if known && rem < cn.minRemaining {
		return false
	}
	return true
}

func (r *Router) recordOutcome(leaf, model string, out *agent.Outcome) {
	r.mu.Lock()
	defer r.mu.Unlock()

	ps := r.pairLocked(pairKey{leaf: leaf, model: model})
	nowUnix := r.now().Unix()
	if out.Limits != nil {
		ps.limits = cloneLimits(out.Limits)
		ps.probed = true
		ps.probedAt = nowUnix
	}
	if out.Reason == "rate_limit" {
		ps.exhausted = true
		ps.exhaustedUntil = exhaustionDeadline(out.ResetsAt, ps.limits)
	}
}

func (r *Router) pairLocked(key pairKey) *pairState {
	ps, ok := r.pairs[key]
	if !ok {
		ps = &pairState{}
		r.pairs[key] = ps
	}
	return ps
}

func (r *Router) nearestReset(route string, modelOf func(Profile) string) *int64 {
	type leafModel struct {
		cn    compiledNode
		model string
	}
	leaves := r.graph.Leaves(route)
	targets := make([]leafModel, 0, len(leaves))
	for _, name := range leaves {
		d, ready := r.drivers[name]
		if !ready {
			continue
		}
		cn := r.graph.nodes[name]
		targets = append(targets, leafModel{
			cn:    cn,
			model: modelOf(Profile{Name: name, Type: cn.typ, Driver: d}),
		})
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	var best *int64
	consider := func(ts int64) {
		if best == nil || ts < *best {
			v := ts
			best = &v
		}
	}

	for _, t := range targets {
		ps := r.pairs[pairKey{leaf: t.cn.name, model: t.model}]
		if ps == nil {
			continue
		}
		if ps.exhausted && ps.exhaustedUntil != nil {
			consider(*ps.exhaustedUntil)
		}
		if ps.limits != nil {
			_, _, rejected := remaining(ps.limits)
			for _, w := range ps.limits.Windows {
				if w.ResetsAt == nil {
					continue
				}
				if rejected || 100-w.UsedPercent < t.cn.minRemaining {
					consider(*w.ResetsAt)
				}
			}
		}
	}
	return best
}

func remaining(l *agent.Limits) (rem float64, known bool, rejected bool) {
	if l == nil {
		return 0, false, false
	}
	if l.Status != nil && *l.Status == "rejected" {
		return 0, true, true
	}
	if len(l.Windows) == 0 {
		return 0, false, false
	}
	minRem := math.Inf(1)
	for _, w := range l.Windows {
		if r := 100 - w.UsedPercent; r < minRem {
			minRem = r
		}
	}
	return minRem, true, false
}

func earliestWindowReset(l *agent.Limits) (int64, bool) {
	if l == nil {
		return 0, false
	}
	var best int64
	found := false
	for _, w := range l.Windows {
		if w.ResetsAt == nil {
			continue
		}
		if !found || *w.ResetsAt < best {
			best = *w.ResetsAt
			found = true
		}
	}
	return best, found
}

// exhaustionDeadline определяет срок исчерпания: сначала Outcome.ResetsAt, затем ResetsAt окна с наибольшим
// UsedPercent из лимитов пары, иначе nil (до конца роутера).
func exhaustionDeadline(outReset *int64, l *agent.Limits) *int64 {
	if outReset != nil {
		v := *outReset
		return &v
	}
	if l == nil || len(l.Windows) == 0 {
		return nil
	}
	maxUsed := math.Inf(-1)
	var best *int64
	for _, w := range l.Windows {
		if w.UsedPercent > maxUsed {
			maxUsed = w.UsedPercent
			best = w.ResetsAt
		} else if w.UsedPercent == maxUsed && w.ResetsAt != nil {
			if best == nil || *w.ResetsAt < *best {
				best = w.ResetsAt
			}
		}
	}
	if best == nil {
		return nil
	}
	v := *best
	return &v
}

func cloneLimits(l *agent.Limits) *agent.Limits {
	if l == nil {
		return nil
	}
	cp := &agent.Limits{}
	if l.Status != nil {
		s := *l.Status
		cp.Status = &s
	}
	if l.Reason != nil {
		s := *l.Reason
		cp.Reason = &s
	}
	if l.Windows != nil {
		cp.Windows = make(map[string]agent.Window, len(l.Windows))
		for k, w := range l.Windows {
			wcp := agent.Window{UsedPercent: w.UsedPercent}
			if w.ResetsAt != nil {
				v := *w.ResetsAt
				wcp.ResetsAt = &v
			}
			cp.Windows[k] = wcp
		}
	}
	return cp
}
