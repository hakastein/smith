package router_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/router"
)

func TestCompileBalanceParallelValidation(t *testing.T) {
	t.Parallel()
	ff := newFakeFactory()
	facts := router.Factories{"drv": ff.factory()}

	cases := []struct {
		name  string
		nodes []router.Node
		facts router.Factories
		want  error
	}{
		{
			name: "parallel кандидатом fallback",
			nodes: []router.Node{
				leafNode("a", 0),
				{Name: "p", Type: router.Parallel, Candidates: []string{"a"}},
				{Name: "fb", Type: router.Fallback, Candidates: []string{"p"}},
			},
			facts: facts,
			want:  router.ErrParallelNested,
		},
		{
			name: "parallel кандидатом balance",
			nodes: []router.Node{
				leafNode("a", 0),
				{Name: "p", Type: router.Parallel, Candidates: []string{"a"}},
				{Name: "bal", Type: router.Balance, Candidates: []string{"p"}},
			},
			facts: facts,
			want:  router.ErrParallelNested,
		},
		{
			name: "parallel кандидатом parallel",
			nodes: []router.Node{
				leafNode("a", 0),
				{Name: "p1", Type: router.Parallel, Candidates: []string{"a"}},
				{Name: "p2", Type: router.Parallel, Candidates: []string{"p1"}},
			},
			facts: facts,
			want:  router.ErrParallelNested,
		},
		{
			name: "balance с кандидатом fallback",
			nodes: []router.Node{
				leafNode("a", 0),
				{Name: "fb", Type: router.Fallback, Candidates: []string{"a"}},
				{Name: "bal", Type: router.Balance, Candidates: []string{"fb"}},
			},
			facts: facts,
			want:  router.ErrBalanceCandidate,
		},
		{
			name: "balance с кандидатом balance",
			nodes: []router.Node{
				leafNode("a", 0),
				{Name: "b1", Type: router.Balance, Candidates: []string{"a"}},
				{Name: "b2", Type: router.Balance, Candidates: []string{"b1"}},
			},
			facts: facts,
			want:  router.ErrBalanceCandidate,
		},
		{
			name: "Require у fallback",
			nodes: []router.Node{
				leafNode("a", 0),
				{Name: "fb", Type: router.Fallback, Candidates: []string{"a"}, Require: router.RequireAll},
			},
			facts: facts,
			want:  router.ErrRequire,
		},
		{
			name: "Require у balance",
			nodes: []router.Node{
				leafNode("a", 0),
				{Name: "bal", Type: router.Balance, Candidates: []string{"a"}, Require: router.RequireAny},
			},
			facts: facts,
			want:  router.ErrRequire,
		},
		{
			name: "Require у листа",
			nodes: []router.Node{
				{Name: "a", Type: "drv", Require: router.RequireAny},
			},
			facts: facts,
			want:  router.ErrRequire,
		},
		{
			name: "неизвестное значение Require",
			nodes: []router.Node{
				leafNode("a", 0),
				{Name: "p", Type: router.Parallel, Candidates: []string{"a"}, Require: "most"},
			},
			facts: facts,
			want:  router.ErrRequire,
		},
		{
			name: "Scope у parallel",
			nodes: []router.Node{
				leafNode("a", 0),
				{Name: "p", Type: router.Parallel, Candidates: []string{"a"}, Scope: router.ScopeRun},
			},
			facts: facts,
			want:  router.ErrScope,
		},
		{
			name: "зарезервированный тип Balance в Factories",
			nodes: []router.Node{
				leafNode("a", 0),
			},
			facts: router.Factories{"drv": ff.factory(), router.Balance: ff.factory()},
			want:  router.ErrUnknownType,
		},
		{
			name: "зарезервированный тип Parallel в Factories",
			nodes: []router.Node{
				leafNode("a", 0),
			},
			facts: router.Factories{"drv": ff.factory(), router.Parallel: ff.factory()},
			want:  router.ErrUnknownType,
		},
		{
			name: "пустые Candidates у balance",
			nodes: []router.Node{
				{Name: "bal", Type: router.Balance},
			},
			facts: facts,
			want:  router.ErrNoCandidates,
		},
		{
			name: "пустые Candidates у parallel",
			nodes: []router.Node{
				{Name: "p", Type: router.Parallel},
			},
			facts: facts,
			want:  router.ErrNoCandidates,
		},
		{
			name: "MinRemaining у balance",
			nodes: []router.Node{
				leafNode("a", 0),
				{Name: "bal", Type: router.Balance, Candidates: []string{"a"}, MinRemaining: 10},
			},
			facts: facts,
			want:  router.ErrMinRemaining,
		},
		{
			name: "MinRemaining у parallel",
			nodes: []router.Node{
				leafNode("a", 0),
				{Name: "p", Type: router.Parallel, Candidates: []string{"a"}, MinRemaining: 10},
			},
			facts: facts,
			want:  router.ErrMinRemaining,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := router.Compile(tc.nodes, tc.facts)
			require.Error(t, err)
			assert.ErrorIs(t, err, tc.want)
		})
	}

	t.Run("валидная композиция parallel(balance, fallback) и fallback(balance, balance)", func(t *testing.T) {
		t.Parallel()
		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			leafNode("b", 0),
			leafNode("c", 0),
			leafNode("d", 0),
			{Name: "b1", Type: router.Balance, Candidates: []string{"a", "b"}},
			{Name: "b2", Type: router.Balance, Candidates: []string{"c", "d"}},
			{Name: "fb1", Type: router.Fallback, Candidates: []string{"c", "d"}},
			{Name: "par", Type: router.Parallel, Candidates: []string{"b1", "fb1"}},
			{Name: "fb2", Type: router.Fallback, Candidates: []string{"b1", "b2"}},
		}, facts)
		require.NoError(t, err)
		assert.Equal(t, []string{"a", "b", "c", "d"}, g.Leaves("par"))
		assert.Equal(t, []string{"a", "b", "c", "d"}, g.Leaves("fb2"))
	})
}

func TestBalanceOrdering(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("наибольший остаток и порог MinRemaining", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		ff.driver("a").set("m", probeResult{limits: limitsWith("allowed", 70, nil)}) // остаток 30
		ff.driver("b").set("m", probeResult{limits: limitsWith("allowed", 30, nil)}) // остаток 70
		ff.driver("c").set("m", probeResult{limits: limitsWith("allowed", 50, nil)}) // остаток 50

		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			leafNode("b", 0),
			leafNode("c", 0),
			{Name: "pool", Type: router.Balance, Candidates: []string{"a", "b", "c"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		ready := g.Check(ctx, []string{"pool"}, nil)
		r, err := router.New(g, ready, testSetup(), newClock(1000).now)
		require.NoError(t, err)

		var picked string
		out, err := r.Run(ctx, "pool", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
			picked = p.Name
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.True(t, out.OK)
		assert.Equal(t, "b", picked)

		// Порог 80 у листа с остатком 70 -> выбирается 50 (c).
		g2, err := router.Compile([]router.Node{
			leafNode("a", 0),
			leafNode("b", 80),
			leafNode("c", 0),
			{Name: "pool", Type: router.Balance, Candidates: []string{"a", "b", "c"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		ready2 := g2.Check(ctx, []string{"pool"}, nil)
		r2, err := router.New(g2, ready2, testSetup(), newClock(1000).now)
		require.NoError(t, err)

		picked = ""
		out, err = r2.Run(ctx, "pool", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
			picked = p.Name
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.True(t, out.OK)
		assert.Equal(t, "c", picked)
	})

	t.Run("rejected пропускается", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		ff.driver("a").set("m", probeResult{limits: limitsWith("rejected", 0, ptr(int64(2000)))})
		ff.driver("b").set("m", probeResult{limits: limitsWith("allowed", 80, nil)})

		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			leafNode("b", 0),
			{Name: "pool", Type: router.Balance, Candidates: []string{"a", "b"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(ctx, []string{"pool"}, nil), testSetup(), newClock(1000).now)
		require.NoError(t, err)

		var picked string
		out, err := r.Run(ctx, "pool", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
			picked = p.Name
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.True(t, out.OK)
		assert.Equal(t, "b", picked)
	})

	t.Run("неизвестный остаток после известного", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		ff.driver("unk").set("m", probeResult{err: errors.New("probe failed")})
		ff.driver("known").set("m", probeResult{limits: limitsWith("allowed", 60, nil)}) // остаток 40

		g, err := router.Compile([]router.Node{
			leafNode("unk", 0),
			leafNode("known", 0),
			{Name: "pool", Type: router.Balance, Candidates: []string{"unk", "known"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(ctx, []string{"pool"}, nil), testSetup(), newClock(1000).now)
		require.NoError(t, err)

		var order []string
		out, err := r.Run(ctx, "pool", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
			order = append(order, p.Name)
			if p.Name == "known" {
				return &agent.Outcome{OK: false, Reason: "rate_limit"}, nil
			}
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.True(t, out.OK)
		assert.Equal(t, []string{"known", "unk"}, order)
	})

	t.Run("несколько неизвестных в порядке конфига", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		ff.driver("a").set("m", probeResult{limits: nil})
		ff.driver("b").set("m", probeResult{err: errors.New("boom")})

		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			leafNode("b", 0),
			{Name: "pool", Type: router.Balance, Candidates: []string{"a", "b"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(ctx, []string{"pool"}, nil), testSetup(), newClock(1000).now)
		require.NoError(t, err)

		var picked string
		out, err := r.Run(ctx, "pool", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
			picked = p.Name
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.True(t, out.OK)
		assert.Equal(t, "a", picked)
	})

	t.Run("равный остаток сохраняет порядок конфига", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		ff.driver("a").set("m", probeResult{limits: limitsWith("allowed", 50, nil)})
		ff.driver("b").set("m", probeResult{limits: limitsWith("allowed", 50, nil)})

		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			leafNode("b", 0),
			{Name: "pool", Type: router.Balance, Candidates: []string{"a", "b"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(ctx, []string{"pool"}, nil), testSetup(), newClock(1000).now)
		require.NoError(t, err)

		var picked string
		out, err := r.Run(ctx, "pool", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
			picked = p.Name
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.True(t, out.OK)
		assert.Equal(t, "a", picked)
	})

	t.Run("ранжирование по квоте модели каждого кандидата", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		ff.driver("a").set("m1", probeResult{limits: limitsWith("allowed", 80, nil)}) // остаток 20
		ff.driver("a").set("m2", probeResult{limits: limitsWith("allowed", 10, nil)}) // не должна использоваться
		ff.driver("b").set("m1", probeResult{limits: limitsWith("allowed", 90, nil)}) // не должна использоваться
		ff.driver("b").set("m2", probeResult{limits: limitsWith("allowed", 40, nil)}) // остаток 60

		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			leafNode("b", 0),
			{Name: "pool", Type: router.Balance, Candidates: []string{"a", "b"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(ctx, []string{"pool"}, nil), testSetup(), newClock(1000).now)
		require.NoError(t, err)

		modelFor := func(p router.Profile) string {
			if p.Name == "a" {
				return "m1"
			}
			return "m2"
		}
		var picked string
		out, err := r.Run(ctx, "pool", modelFor, func(p router.Profile) (*agent.Outcome, error) {
			picked = p.Name
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.True(t, out.OK)
		assert.Equal(t, "b", picked)
		assert.Equal(t, []string{"m1"}, ff.driver("a").callModels())
		assert.Equal(t, []string{"m2"}, ff.driver("b").callModels())
	})
}

func TestBalanceParallelProbeOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	ff := newFakeFactory()
	ff.gapsByBin["unready"] = []drivers.Gap{{ID: "auth", Message: "нет входа"}}

	// Барьер: каждый из 3 готовых кандидатов ждёт, пока все 3 войдут в Limits одновременно.
	var arrived atomic.Int32
	allArrived := make(chan struct{})
	barrier := func(_ context.Context, _ string) {
		if arrived.Add(1) == 3 {
			close(allArrived)
		}
		<-allArrived
	}

	for _, name := range []string{"a", "b", "c"} {
		d := ff.driver(name)
		d.onProbe = barrier
	}
	ff.driver("a").set("ma", probeResult{limits: limitsWith("allowed", 60, nil)})
	ff.driver("b").set("mb", probeResult{limits: limitsWith("allowed", 20, nil)})
	ff.driver("c").set("mc", probeResult{limits: limitsWith("allowed", 40, nil)})

	g, err := router.Compile([]router.Node{
		leafNode("unready", 0),
		leafNode("a", 0),
		leafNode("b", 0),
		leafNode("c", 0),
		{Name: "pool", Type: router.Balance, Candidates: []string{"unready", "a", "b", "c"}},
	}, router.Factories{"drv": ff.factory()})
	require.NoError(t, err)

	ready := g.Check(ctx, []string{"pool"}, nil)
	gaps, warns := ready.Route("pool")
	assert.Empty(t, gaps)
	assert.Len(t, warns, 1)

	r, err := router.New(g, ready, testSetup(), newClock(1000).now)
	require.NoError(t, err)

	modelFor := func(p router.Profile) string { return "m" + p.Name }

	var picked string
	out, err := r.Run(ctx, "pool", modelFor, func(p router.Profile) (*agent.Outcome, error) {
		picked = p.Name
		return &agent.Outcome{OK: true}, nil
	})
	require.NoError(t, err)
	assert.True(t, out.OK)
	assert.Equal(t, "b", picked)

	assert.Equal(t, []string{"ma"}, ff.driver("a").callModels())
	assert.Equal(t, []string{"mb"}, ff.driver("b").callModels())
	assert.Equal(t, []string{"mc"}, ff.driver("c").callModels())
	assert.Equal(t, 0, ff.driver("unready").callCount())
	assert.Equal(t, int64(0), ff.newCount("unready"))

	// Повторный Run не вызывает новых опросов.
	out, err = r.Run(ctx, "pool", modelFor, func(p router.Profile) (*agent.Outcome, error) {
		picked = p.Name
		return &agent.Outcome{OK: true}, nil
	})
	require.NoError(t, err)
	assert.True(t, out.OK)
	assert.Equal(t, "b", picked)
	assert.Equal(t, 1, ff.driver("a").callCount())
	assert.Equal(t, 1, ff.driver("b").callCount())
	assert.Equal(t, 1, ff.driver("c").callCount())
}

func TestBalanceScope(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	runScenario := func(t *testing.T, scope router.Scope) string {
		t.Helper()
		ff := newFakeFactory()
		ff.driver("a").set("m", probeResult{limits: limitsWith("allowed", 30, nil)}) // остаток 70
		ff.driver("b").set("m", probeResult{limits: limitsWith("allowed", 50, nil)}) // остаток 50

		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			leafNode("b", 0),
			{Name: "pool", Type: router.Balance, Candidates: []string{"a", "b"}, Scope: scope},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(ctx, []string{"pool", "b"}, nil), testSetup(), newClock(1000).now)
		require.NoError(t, err)

		modelFor := func(router.Profile) string { return "m" }

		// Первый Run на pool: выбран a (70), Outcome.Limits снижает его остаток до 60.
		var first string
		_, err = r.Run(ctx, "pool", modelFor, func(p router.Profile) (*agent.Outcome, error) {
			first = p.Name
			return &agent.Outcome{OK: true, Limits: limitsWith("allowed", 40, nil)}, nil
		})
		require.NoError(t, err)
		require.Equal(t, "a", first)

		// Обновляем остаток b через Outcome.Limits до 90.
		_, err = r.Run(ctx, "b", modelFor, func(p router.Profile) (*agent.Outcome, error) {
			return &agent.Outcome{OK: true, Limits: limitsWith("allowed", 10, nil)}, nil
		})
		require.NoError(t, err)

		// Второй Run на pool.
		var second string
		_, err = r.Run(ctx, "pool", modelFor, func(p router.Profile) (*agent.Outcome, error) {
			second = p.Name
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		return second
	}

	assert.Equal(t, "a", runScenario(t, router.ScopeRun))
	assert.Equal(t, "b", runScenario(t, router.ScopeStage))
}

func TestBalanceFailoverAndExhaustion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	ff := newFakeFactory()
	ff.driver("a").set("m", probeResult{limits: limitsWith("allowed", 70, ptr(int64(3000)))}) // остаток 30
	ff.driver("b").set("m", probeResult{limits: limitsWith("allowed", 20, ptr(int64(2500)))}) // остаток 80
	ff.driver("c").set("m", probeResult{limits: limitsWith("allowed", 40, ptr(int64(1800)))}) // остаток 60

	g, err := router.Compile([]router.Node{
		leafNode("a", 0),
		leafNode("b", 0),
		leafNode("c", 0),
		{Name: "pool", Type: router.Balance, Candidates: []string{"a", "b", "c"}},
	}, router.Factories{"drv": ff.factory()})
	require.NoError(t, err)

	r, err := router.New(g, g.Check(ctx, []string{"pool"}, nil), testSetup(), newClock(1000).now)
	require.NoError(t, err)

	modelFor := func(router.Profile) string { return "m" }

	// rate_limit на лучшем (b) -> вторая попытка на следующем по остатку (c).
	var tried []string
	out, err := r.Run(ctx, "pool", modelFor, func(p router.Profile) (*agent.Outcome, error) {
		tried = append(tried, p.Name)
		if p.Name == "b" {
			return &agent.Outcome{OK: false, Reason: "rate_limit", ResetsAt: ptr(int64(2200))}, nil
		}
		return &agent.Outcome{OK: true}, nil
	})
	require.NoError(t, err)
	assert.True(t, out.OK)
	assert.Equal(t, []string{"b", "c"}, tried)

	// Исчерпываем оставшиеся c и a -> исход rate_limit с ближайшим сроком (1800 от c).
	tried = nil
	out, err = r.Run(ctx, "pool", modelFor, func(p router.Profile) (*agent.Outcome, error) {
		tried = append(tried, p.Name)
		if p.Name == "c" {
			return &agent.Outcome{OK: false, Reason: "rate_limit", ResetsAt: ptr(int64(1800))}, nil
		}
		return &agent.Outcome{OK: false, Reason: "rate_limit", ResetsAt: ptr(int64(2600))}, nil
	})
	require.NoError(t, err)
	assert.False(t, out.OK)
	assert.Equal(t, "rate_limit", out.Reason)
	require.NotNil(t, out.ResetsAt)
	assert.Equal(t, int64(1800), *out.ResetsAt)
	assert.Equal(t, []string{"c", "a"}, tried)
}

func TestFallbackOfBalances(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("первый пул ниже порога — выбор во втором по остатку", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		ff.driver("a").set("m", probeResult{limits: limitsWith("allowed", 90, nil)}) // остаток 10 < 20
		ff.driver("b").set("m", probeResult{limits: limitsWith("allowed", 85, nil)}) // остаток 15 < 20
		ff.driver("c").set("m", probeResult{limits: limitsWith("allowed", 60, nil)}) // остаток 40
		ff.driver("d").set("m", probeResult{limits: limitsWith("allowed", 30, nil)}) // остаток 70

		g, err := router.Compile([]router.Node{
			leafNode("a", 20),
			leafNode("b", 20),
			leafNode("c", 10),
			leafNode("d", 10),
			{Name: "p1", Type: router.Balance, Candidates: []string{"a", "b"}},
			{Name: "p2", Type: router.Balance, Candidates: []string{"c", "d"}},
			{Name: "root", Type: router.Fallback, Candidates: []string{"p1", "p2"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(ctx, []string{"root"}, nil), testSetup(), newClock(1000).now)
		require.NoError(t, err)

		var picked string
		out, err := r.Run(ctx, "root", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
			picked = p.Name
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.True(t, out.OK)
		assert.Equal(t, "d", picked)
	})

	t.Run("rate_limit на последнем листе первого пула — попытка во втором пуле", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		ff.driver("a").set("m", probeResult{limits: limitsWith("allowed", 90, nil)}) // ниже порога
		ff.driver("b").set("m", probeResult{limits: limitsWith("allowed", 40, nil)}) // последний доступный в p1
		ff.driver("c").set("m", probeResult{limits: limitsWith("allowed", 50, nil)}) // остаток 50
		ff.driver("d").set("m", probeResult{limits: limitsWith("allowed", 20, nil)}) // остаток 80

		g, err := router.Compile([]router.Node{
			leafNode("a", 20),
			leafNode("b", 20),
			leafNode("c", 10),
			leafNode("d", 10),
			{Name: "p1", Type: router.Balance, Candidates: []string{"a", "b"}},
			{Name: "p2", Type: router.Balance, Candidates: []string{"c", "d"}},
			{Name: "root", Type: router.Fallback, Candidates: []string{"p1", "p2"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(ctx, []string{"root"}, nil), testSetup(), newClock(1000).now)
		require.NoError(t, err)

		var tried []string
		out, err := r.Run(ctx, "root", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
			tried = append(tried, p.Name)
			if p.Name == "b" {
				return &agent.Outcome{OK: false, Reason: "rate_limit"}, nil
			}
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.True(t, out.OK)
		assert.Equal(t, []string{"b", "d"}, tried)
	})
}

func TestParallelBranchesAndRunError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ff := newFakeFactory()

	g, err := router.Compile([]router.Node{
		leafNode("a", 0),
		leafNode("b", 0),
		leafNode("c", 0),
		{Name: "poolA", Type: router.Balance, Candidates: []string{"a", "b"}},
		{Name: "fbC", Type: router.Fallback, Candidates: []string{"c"}},
		{Name: "parDefault", Type: router.Parallel, Candidates: []string{"poolA", "fbC"}},
		{Name: "parAll", Type: router.Parallel, Candidates: []string{"fbC", "poolA"}, Require: router.RequireAll},
	}, router.Factories{"drv": ff.factory()})
	require.NoError(t, err)

	branches, req, ok := g.Branches("parDefault")
	require.True(t, ok)
	assert.Equal(t, []string{"poolA", "fbC"}, branches)
	assert.Equal(t, router.RequireAny, req)

	// Изменение возвращённого среза не меняет граф.
	branches[0] = "mutated"
	branches2, _, ok := g.Branches("parDefault")
	require.True(t, ok)
	assert.Equal(t, []string{"poolA", "fbC"}, branches2)

	branchesAll, reqAll, ok := g.Branches("parAll")
	require.True(t, ok)
	assert.Equal(t, []string{"fbC", "poolA"}, branchesAll)
	assert.Equal(t, router.RequireAll, reqAll)

	// Одиночные и неизвестные маршруты -> ok == false.
	for _, route := range []string{"a", "poolA", "fbC", "missing"} {
		b, rq, isPar := g.Branches(route)
		assert.False(t, isPar, route)
		assert.Nil(t, b, route)
		assert.Empty(t, rq, route)
	}

	// Run на parallel -> ErrParallelRoute, attempt и Limits не вызываются.
	r, err := router.New(g, g.Check(ctx, []string{"parDefault"}, nil), testSetup(), newClock(1000).now)
	require.NoError(t, err)

	attemptCalled := false
	out, err := r.Run(ctx, "parDefault", func(router.Profile) string { return "m" }, func(router.Profile) (*agent.Outcome, error) {
		attemptCalled = true
		return &agent.Outcome{OK: true}, nil
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, router.ErrParallelRoute)
	assert.Nil(t, out)
	assert.False(t, attemptCalled)
	assert.Equal(t, 0, ff.driver("a").callCount())
	assert.Equal(t, 0, ff.driver("b").callCount())
	assert.Equal(t, 0, ff.driver("c").callCount())
}

func TestParallelReadiness(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("RequireAny и RequireAll с одной неготовой веткой", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		ff.gapsByBin["a"] = []drivers.Gap{{ID: "auth", Message: "нет входа"}}

		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			leafNode("b", 0),
			{Name: "b1", Type: router.Balance, Candidates: []string{"a"}},
			{Name: "b2", Type: router.Balance, Candidates: []string{"b"}},
			{Name: "parAny", Type: router.Parallel, Candidates: []string{"b1", "b2"}, Require: router.RequireAny},
			{Name: "parAll", Type: router.Parallel, Candidates: []string{"b1", "b2"}, Require: router.RequireAll},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		ready := g.Check(ctx, []string{"parAny", "parAll"}, nil)

		gaps, warns := ready.Route("parAny")
		assert.Empty(t, gaps)
		require.Len(t, warns, 1)
		assert.Equal(t, "a", warns[0].Leaf)
		assert.Equal(t, "auth", warns[0].ID)

		gaps, warns = ready.Route("parAll")
		require.Len(t, gaps, 1)
		assert.Equal(t, "a", gaps[0].Leaf)
		assert.Equal(t, "auth", gaps[0].ID)
		assert.Empty(t, warns)

		// Общие листья проверены ровно один раз.
		assert.Equal(t, int64(1), ff.gapsCount("a"))
		assert.Equal(t, int64(1), ff.gapsCount("b"))
	})

	t.Run("обе ветки неготовы при RequireAny", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		ff.gapsByBin["a"] = []drivers.Gap{{ID: "auth", Message: "нет входа"}}
		ff.gapsByBin["b"] = []drivers.Gap{{ID: "bin", Message: "нет CLI"}}

		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			leafNode("b", 0),
			{Name: "parAny", Type: router.Parallel, Candidates: []string{"a", "b"}, Require: router.RequireAny},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		ready := g.Check(ctx, []string{"parAny"}, nil)
		gaps, warns := ready.Route("parAny")
		assert.Len(t, gaps, 2)
		assert.Empty(t, warns)
	})

	t.Run("общий лист веток проверяется по разу и RequireAll не примешивает предупреждения готовой ветки в gaps", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		ff.gapsByBin["w"] = []drivers.Gap{{ID: "auth", Message: "нет входа"}}
		ff.gapsByBin["bad"] = []drivers.Gap{{ID: "bin", Message: "нет CLI"}}

		g, err := router.Compile([]router.Node{
			leafNode("w", 0),
			leafNode("ok", 0),
			leafNode("bad", 0),
			{Name: "b1", Type: router.Fallback, Candidates: []string{"w", "ok"}},
			{Name: "b2", Type: router.Balance, Candidates: []string{"bad"}},
			{Name: "b3", Type: router.Balance, Candidates: []string{"ok"}},
			{Name: "parAll", Type: router.Parallel, Candidates: []string{"b1", "b2", "b3"}, Require: router.RequireAll},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		ready := g.Check(ctx, []string{"parAll"}, nil)
		gaps, warns := ready.Route("parAll")
		require.Len(t, gaps, 1)
		assert.Equal(t, "bad", gaps[0].Leaf)
		assert.Empty(t, warns)

		assert.Equal(t, int64(1), ff.gapsCount("ok"))
		assert.Equal(t, int64(1), ff.gapsCount("w"))
		assert.Equal(t, int64(1), ff.gapsCount("bad"))
	})
}

func TestParallelConcurrentBalanceBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	ff := newFakeFactory()
	ff.driver("a").set("m", probeResult{limits: limitsWith("allowed", 20, nil)}) // остаток 80
	ff.driver("b").set("m", probeResult{limits: limitsWith("allowed", 50, nil)}) // остаток 50
	ff.driver("c").set("m", probeResult{limits: limitsWith("allowed", 60, nil)}) // остаток 40
	ff.driver("d").set("m", probeResult{limits: limitsWith("allowed", 10, nil)}) // остаток 90

	g, err := router.Compile([]router.Node{
		leafNode("a", 0),
		leafNode("b", 0),
		leafNode("c", 0),
		leafNode("d", 0),
		{Name: "left", Type: router.Balance, Candidates: []string{"a", "b"}},
		{Name: "right", Type: router.Balance, Candidates: []string{"c", "d"}},
		{Name: "review", Type: router.Parallel, Candidates: []string{"left", "right"}, Require: router.RequireAll},
	}, router.Factories{"drv": ff.factory()})
	require.NoError(t, err)

	branches, req, ok := g.Branches("review")
	require.True(t, ok)
	require.Equal(t, []string{"left", "right"}, branches)
	require.Equal(t, router.RequireAll, req)

	r, err := router.New(g, g.Check(ctx, []string{"review"}, nil), testSetup(), newClock(1000).now)
	require.NoError(t, err)

	modelFor := func(router.Profile) string { return "m" }
	results := make([]string, len(branches))
	errs := make([]error, len(branches))

	var wg sync.WaitGroup
	for i, br := range branches {
		wg.Add(1)
		go func(i int, br string) {
			defer wg.Done()
			_, err := r.Run(ctx, br, modelFor, func(p router.Profile) (*agent.Outcome, error) {
				if p.Name == "a" {
					// Проверяем failover внутри ветки left: a -> b.
					return &agent.Outcome{OK: false, Reason: "rate_limit"}, nil
				}
				results[i] = p.Name
				return &agent.Outcome{OK: true}, nil
			})
			errs[i] = err
		}(i, br)
	}
	wg.Wait()

	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	assert.Equal(t, "b", results[0])
	assert.Equal(t, "d", results[1])
	assert.NotEqual(t, results[0], results[1])

	// Имена веток не меняются после failover внутри ветки.
	branchesAfter, _, ok := g.Branches("review")
	require.True(t, ok)
	assert.Equal(t, []string{"left", "right"}, branchesAfter)
}

func TestParallelSharedLeafConcurrent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	ff := newFakeFactory()
	ff.driver("a").set("m", probeResult{limits: limitsWith("allowed", 60, nil)}) // остаток 40
	ff.driver("b").set("m", probeResult{limits: limitsWith("allowed", 10, nil)}) // остаток 90 (общий лист)
	ff.driver("c").set("m", probeResult{limits: limitsWith("allowed", 50, nil)}) // остаток 50

	g, err := router.Compile([]router.Node{
		leafNode("a", 0),
		leafNode("b", 0),
		leafNode("c", 0),
		{Name: "left", Type: router.Balance, Candidates: []string{"a", "b"}},
		{Name: "right", Type: router.Balance, Candidates: []string{"b", "c"}},
		{Name: "review", Type: router.Parallel, Candidates: []string{"left", "right"}},
	}, router.Factories{"drv": ff.factory()})
	require.NoError(t, err)

	r, err := router.New(g, g.Check(ctx, []string{"review"}, nil), testSetup(), newClock(1000).now)
	require.NoError(t, err)

	branches, _, ok := g.Branches("review")
	require.True(t, ok)

	modelFor := func(router.Profile) string { return "m" }
	results := make([]string, len(branches))
	errs := make([]error, len(branches))

	var wg sync.WaitGroup
	for i, br := range branches {
		wg.Add(1)
		go func(i int, br string) {
			defer wg.Done()
			_, err := r.Run(ctx, br, modelFor, func(p router.Profile) (*agent.Outcome, error) {
				if p.Name == "b" {
					return &agent.Outcome{OK: false, Reason: "rate_limit"}, nil
				}
				results[i] = p.Name
				return &agent.Outcome{OK: true}, nil
			})
			errs[i] = err
		}(i, br)
	}
	wg.Wait()

	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	assert.Equal(t, "a", results[0])
	assert.Equal(t, "c", results[1])
	assert.Equal(t, 1, ff.driver("b").callCount())
}
