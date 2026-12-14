package router

import (
	"context"
	"fmt"

	"github.com/hakastein/smith/drivers"
)

// LeafGap — пробел окружения конкретного листа.
type LeafGap struct {
	Leaf string
	drivers.Gap
}

// Readiness — результат проверки готовности маршрутов графа.
type Readiness struct {
	graph    *Graph
	checked  map[string]bool
	leafGaps map[string][]LeafGap
}

// Check — готовность маршрутов routes: пробелы листьев, достижимых из них, по одному вызову Factory.Gaps на лист.
func (g *Graph) Check(ctx context.Context, routes []string, env map[string]string) *Readiness {
	r := &Readiness{
		graph:    g,
		checked:  make(map[string]bool),
		leafGaps: make(map[string][]LeafGap),
	}
	for _, route := range routes {
		for _, leaf := range g.Leaves(route) {
			if r.checked[leaf] {
				continue
			}
			r.checked[leaf] = true
			cn := g.nodes[leaf]
			var gaps []LeafGap
			for _, gap := range cn.gaps {
				gaps = append(gaps, LeafGap{Leaf: leaf, Gap: gap})
			}
			if f := g.factories[cn.typ]; f.Gaps != nil {
				for _, gap := range f.Gaps(ctx, cn.settings, env) {
					gaps = append(gaps, LeafGap{Leaf: leaf, Gap: gap})
				}
			}
			r.leafGaps[leaf] = gaps
		}
	}
	return r
}

// Route — пробелы маршрута: gaps не пусты — маршрут не готов; warnings — неготовые листья готового маршрута.
func (r *Readiness) Route(name string) (gaps, warnings []LeafGap) {
	if _, ok := r.graph.nodes[name]; !ok {
		return []LeafGap{{
			Gap: drivers.Gap{
				ID:      "route",
				Message: fmt.Sprintf("маршрут %q не найден в графе", name),
			},
		}}, nil
	}
	ready, failLeaves, warnLeaves := r.evalNode(name)
	if ready {
		return nil, r.expandLeafGaps(warnLeaves)
	}
	return r.expandLeafGaps(failLeaves), nil
}

func (r *Readiness) evalNode(name string) (ready bool, failLeaves, warnLeaves []string) {
	cn := r.graph.nodes[name]
	if !cn.composite {
		if r.isLeafReady(name) {
			return true, nil, nil
		}
		return false, []string{name}, nil
	}

	var fails, warns []string
	anyReady := false
	allReady := true
	for _, cand := range cn.candidates {
		cReady, cFail, cWarn := r.evalNode(cand)
		if cReady {
			anyReady = true
			warns = append(warns, cWarn...)
		} else {
			allReady = false
			fails = append(fails, cFail...)
		}
	}
	if cn.typ == Parallel && cn.require == RequireAll {
		if allReady {
			return true, nil, warns
		}
		return false, fails, nil
	}
	if anyReady {
		return true, nil, append(warns, fails...)
	}
	return false, fails, nil
}

func (r *Readiness) expandLeafGaps(leaves []string) []LeafGap {
	if len(leaves) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(leaves))
	var out []LeafGap
	for _, leaf := range leaves {
		if seen[leaf] {
			continue
		}
		seen[leaf] = true
		if !r.checked[leaf] {
			out = append(out, LeafGap{
				Leaf: leaf,
				Gap: drivers.Gap{
					ID:      "route",
					Message: fmt.Sprintf("лист %q не проверялся", leaf),
				},
			})
			continue
		}
		out = append(out, r.leafGaps[leaf]...)
	}
	return out
}

func (r *Readiness) isLeafReady(name string) bool {
	return r.checked[name] && len(r.leafGaps[name]) == 0
}
