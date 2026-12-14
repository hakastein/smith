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
	g, w := r.evalNode(name)
	return dedupGaps(g), dedupGaps(w)
}

func (r *Readiness) evalNode(name string) (gaps, warnings []LeafGap) {
	cn := r.graph.nodes[name]
	if !cn.composite {
		lg := r.leafGaps[name]
		if len(lg) > 0 {
			return lg, nil
		}
		return nil, nil
	}

	var allGaps []LeafGap
	var readyWarnings []LeafGap
	var unreadyGaps []LeafGap
	anyReady := false

	for _, cand := range cn.candidates {
		cg, cw := r.evalNode(cand)
		if len(cg) == 0 {
			anyReady = true
			readyWarnings = append(readyWarnings, cw...)
		} else {
			unreadyGaps = append(unreadyGaps, cg...)
			allGaps = append(allGaps, cg...)
		}
	}

	if anyReady {
		return nil, append(unreadyGaps, readyWarnings...)
	}
	return allGaps, nil
}

func (r *Readiness) isLeafReady(name string) bool {
	return r.checked[name] && len(r.leafGaps[name]) == 0
}

type gapKey struct {
	leaf string
	id   string
}

func dedupGaps(in []LeafGap) []LeafGap {
	if len(in) <= 1 {
		return in
	}
	seen := make(map[gapKey]struct{}, len(in))
	out := make([]LeafGap, 0, len(in))
	for _, g := range in {
		k := gapKey{leaf: g.Leaf, id: g.ID}
		if _, ok := seen[k]; ok {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, g)
	}
	return out
}
