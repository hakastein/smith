package router_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/router"
)

type probeResult struct {
	limits *agent.Limits
	err    error
}

type fakeDriver struct {
	mu      sync.Mutex
	results map[string][]probeResult // модель → очередь ответов; последний повторяется
	calls   []string
	onProbe func(ctx context.Context, model string) // необязательный барьер для проверки конкурентности
}

func (d *fakeDriver) Run(context.Context, drivers.Args, *agent.Telemetry) (*agent.Outcome, error) {
	return &agent.Outcome{OK: true}, nil
}

func (d *fakeDriver) Limits(ctx context.Context, model string) (*agent.Limits, error) {
	d.mu.Lock()
	d.calls = append(d.calls, model)
	onProbe := d.onProbe
	d.mu.Unlock()

	if onProbe != nil {
		onProbe(ctx, model)
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	q := d.results[model]
	if len(q) == 0 {
		q = d.results[""]
	}
	if len(q) == 0 {
		return nil, nil
	}
	res := q[0]
	if len(q) > 1 {
		d.results[model] = q[1:]
	}
	return res.limits, res.err
}

func (d *fakeDriver) set(model string, res ...probeResult) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.results == nil {
		d.results = make(map[string][]probeResult)
	}
	d.results[model] = res
}

func (d *fakeDriver) callCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.calls)
}

func (d *fakeDriver) callModels() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]string, len(d.calls))
	copy(out, d.calls)
	return out
}

type fakeFactory struct {
	gapsByBin   map[string][]drivers.Gap
	driverByBin map[string]*fakeDriver
	gapsCalls   map[string]*atomic.Int64
	newCalls    map[string]*atomic.Int64
	mu          sync.Mutex
}

func newFakeFactory() *fakeFactory {
	return &fakeFactory{
		gapsByBin:   make(map[string][]drivers.Gap),
		driverByBin: make(map[string]*fakeDriver),
		gapsCalls:   make(map[string]*atomic.Int64),
		newCalls:    make(map[string]*atomic.Int64),
	}
}

func (f *fakeFactory) driver(bin string) *fakeDriver {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.driverByBin[bin]
	if !ok {
		d = &fakeDriver{}
		f.driverByBin[bin] = d
	}
	return d
}

func (f *fakeFactory) gapsCount(bin string) int64 {
	f.mu.Lock()
	c := f.gapsCalls[bin]
	f.mu.Unlock()
	if c == nil {
		return 0
	}
	return c.Load()
}

func (f *fakeFactory) newCount(bin string) int64 {
	f.mu.Lock()
	c := f.newCalls[bin]
	f.mu.Unlock()
	if c == nil {
		return 0
	}
	return c.Load()
}

func (f *fakeFactory) factory() drivers.Factory {
	return drivers.Factory{
		Gaps: func(_ context.Context, s drivers.Settings, _ map[string]string) []drivers.Gap {
			f.mu.Lock()
			c, ok := f.gapsCalls[s.Bin]
			if !ok {
				c = &atomic.Int64{}
				f.gapsCalls[s.Bin] = c
			}
			gaps := f.gapsByBin[s.Bin]
			f.mu.Unlock()
			c.Add(1)
			return gaps
		},
		New: func(s drivers.Settings, _ drivers.Setup) (drivers.Driver, error) {
			f.mu.Lock()
			c, ok := f.newCalls[s.Bin]
			if !ok {
				c = &atomic.Int64{}
				f.newCalls[s.Bin] = c
			}
			d, ok := f.driverByBin[s.Bin]
			if !ok {
				d = &fakeDriver{}
				f.driverByBin[s.Bin] = d
			}
			f.mu.Unlock()
			c.Add(1)
			return d, nil
		},
	}
}

func testSetup() drivers.Setup {
	return drivers.Setup{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func ptr[T any](v T) *T { return &v }

func limitsWith(status string, used float64, resetsAt *int64) *agent.Limits {
	var st *string
	if status != "" {
		st = ptr(status)
	}
	return &agent.Limits{
		Status: st,
		Windows: map[string]agent.Window{
			"five_hour": {UsedPercent: used, ResetsAt: resetsAt},
		},
	}
}

func leafNode(name string, minRem float64) router.Node {
	return router.Node{
		Name:         name,
		Type:         "drv",
		Settings:     drivers.Settings{Bin: name},
		MinRemaining: minRem,
	}
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock(unix int64) *fakeClock {
	return &fakeClock{t: time.Unix(unix, 0)}
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) set(unix int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = time.Unix(unix, 0)
}

func TestCompileValidation(t *testing.T) {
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
			name: "прямой цикл",
			nodes: []router.Node{
				{Name: "a", Type: router.Fallback, Candidates: []string{"a"}},
			},
			facts: facts,
			want:  router.ErrCycle,
		},
		{
			name: "цикл через вложенный fallback",
			nodes: []router.Node{
				{Name: "a", Type: router.Fallback, Candidates: []string{"b"}},
				{Name: "b", Type: router.Fallback, Candidates: []string{"a"}},
			},
			facts: facts,
			want:  router.ErrCycle,
		},
		{
			name: "неизвестный узел в кандидатах",
			nodes: []router.Node{
				{Name: "root", Type: router.Fallback, Candidates: []string{"missing"}},
			},
			facts: facts,
			want:  router.ErrUnknownNode,
		},
		{
			name: "пустое имя узла",
			nodes: []router.Node{
				{Name: "", Type: "drv"},
			},
			facts: facts,
			want:  router.ErrUnknownNode,
		},
		{
			name: "неизвестный тип",
			nodes: []router.Node{
				{Name: "a", Type: "unknown"},
			},
			facts: facts,
			want:  router.ErrUnknownType,
		},
		{
			name:  "зарезервированный ключ fallback в Factories",
			nodes: []router.Node{leafNode("a", 0)},
			facts: router.Factories{"drv": ff.factory(), router.Fallback: ff.factory()},
			want:  router.ErrUnknownType,
		},
		{
			name: "дубликат имени узла",
			nodes: []router.Node{
				leafNode("a", 0),
				leafNode("a", 10),
			},
			facts: facts,
			want:  router.ErrDuplicate,
		},
		{
			name: "дубликат кандидата",
			nodes: []router.Node{
				leafNode("a", 0),
				{Name: "root", Type: router.Fallback, Candidates: []string{"a", "a"}},
			},
			facts: facts,
			want:  router.ErrDuplicate,
		},
		{
			name: "пустой список кандидатов",
			nodes: []router.Node{
				{Name: "root", Type: router.Fallback},
			},
			facts: facts,
			want:  router.ErrNoCandidates,
		},
		{
			name: "MinRemaining меньше нуля",
			nodes: []router.Node{
				leafNode("a", -1),
			},
			facts: facts,
			want:  router.ErrMinRemaining,
		},
		{
			name: "MinRemaining больше ста",
			nodes: []router.Node{
				leafNode("a", 101),
			},
			facts: facts,
			want:  router.ErrMinRemaining,
		},
		{
			name: "MinRemaining у композита",
			nodes: []router.Node{
				leafNode("a", 0),
				{Name: "root", Type: router.Fallback, Candidates: []string{"a"}, MinRemaining: 10},
			},
			facts: facts,
			want:  router.ErrMinRemaining,
		},
		{
			name: "неизвестный Scope",
			nodes: []router.Node{
				leafNode("a", 0),
				{Name: "root", Type: router.Fallback, Candidates: []string{"a"}, Scope: "global"},
			},
			facts: facts,
			want:  router.ErrScope,
		},
		{
			name: "Scope у листа",
			nodes: []router.Node{
				{Name: "a", Type: "drv", Scope: router.ScopeRun},
			},
			facts: facts,
			want:  router.ErrScope,
		},
		{
			name: "Candidates у листа",
			nodes: []router.Node{
				{Name: "a", Type: "drv", Candidates: []string{"b"}},
				leafNode("b", 0),
			},
			facts: facts,
			want:  router.ErrLeafFields,
		},
		{
			name: "Settings у композита",
			nodes: []router.Node{
				leafNode("a", 0),
				{Name: "root", Type: router.Fallback, Candidates: []string{"a"}, Settings: drivers.Settings{Bin: "x"}},
			},
			facts: facts,
			want:  router.ErrLeafFields,
		},
		{
			name: "Gaps у композита",
			nodes: []router.Node{
				leafNode("a", 0),
				{Name: "root", Type: router.Fallback, Candidates: []string{"a"}, Gaps: []drivers.Gap{{ID: "env"}}},
			},
			facts: facts,
			want:  router.ErrLeafFields,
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

	t.Run("корректный вложенный граф и ромб", func(t *testing.T) {
		t.Parallel()
		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			leafNode("b", 50),
			leafNode("c", 100),
			{Name: "sub1", Type: router.Fallback, Candidates: []string{"a", "b"}, Scope: router.ScopeRun},
			{Name: "sub2", Type: router.Fallback, Candidates: []string{"b", "c"}, Scope: router.ScopeStage},
			{Name: "root", Type: router.Fallback, Candidates: []string{"sub1", "sub2"}},
		}, facts)
		require.NoError(t, err)
		assert.NotNil(t, g)
	})
}

func TestLeaves(t *testing.T) {
	t.Parallel()
	ff := newFakeFactory()
	g, err := router.Compile([]router.Node{
		leafNode("a", 0),
		leafNode("b", 0),
		leafNode("c", 0),
		{Name: "sub1", Type: router.Fallback, Candidates: []string{"a", "b"}},
		{Name: "sub2", Type: router.Fallback, Candidates: []string{"b", "c"}},
		{Name: "nested", Type: router.Fallback, Candidates: []string{"sub1", "c"}},
		{Name: "diamond", Type: router.Fallback, Candidates: []string{"sub1", "sub2"}},
	}, router.Factories{"drv": ff.factory()})
	require.NoError(t, err)

	assert.Equal(t, []string{"a", "b", "c"}, g.Leaves("nested"))
	assert.Equal(t, []string{"a", "b", "c"}, g.Leaves("diamond"))
	assert.Equal(t, []string{"a"}, g.Leaves("a"))
	assert.Nil(t, g.Leaves("unknown"))
}

func TestCheck(t *testing.T) {
	t.Parallel()
	ff := newFakeFactory()
	ff.gapsByBin["bad1"] = []drivers.Gap{{ID: "auth-1"}}
	ff.gapsByBin["bad2"] = []drivers.Gap{{ID: "auth-2"}}
	ff.gapsByBin["both"] = []drivers.Gap{{ID: "bin-missing"}}

	nodeBoth := leafNode("both", 0)
	nodeBoth.Gaps = []drivers.Gap{{ID: "env-missing"}}

	nodeOnlyNodeGap := leafNode("nodegap", 0)
	nodeOnlyNodeGap.Gaps = []drivers.Gap{{ID: "env-only"}}

	g, err := router.Compile([]router.Node{
		leafNode("ok", 0),
		leafNode("bad1", 0),
		leafNode("bad2", 0),
		nodeBoth,
		nodeOnlyNodeGap,
		{Name: "partial", Type: router.Fallback, Candidates: []string{"bad1", "ok"}},
		{Name: "broken", Type: router.Fallback, Candidates: []string{"bad1", "bad2"}},
		{Name: "shared", Type: router.Fallback, Candidates: []string{"ok", "bad2"}},
	}, router.Factories{"drv": ff.factory()})
	require.NoError(t, err)

	ready := g.Check(context.Background(), []string{
		"bad1", "both", "nodegap", "partial", "broken", "shared", "missing",
	}, nil)

	// Лист с пробелом фабрики не готов.
	gaps, warns := ready.Route("bad1")
	require.Len(t, gaps, 1)
	assert.Equal(t, "bad1", gaps[0].Leaf)
	assert.Equal(t, "auth-1", gaps[0].ID)
	assert.Empty(t, warns)

	// Лист с Node.Gaps при пустом Factory.Gaps не готов, при этом Factory.Gaps вызвана.
	gaps, warns = ready.Route("nodegap")
	require.Len(t, gaps, 1)
	assert.Equal(t, "nodegap", gaps[0].Leaf)
	assert.Equal(t, "env-only", gaps[0].ID)
	assert.Empty(t, warns)
	assert.Equal(t, int64(1), ff.gapsCount("nodegap"))

	// Лист с обоими источниками пробелов содержит и Node.Gaps, и пробелы фабрики.
	gaps, _ = ready.Route("both")
	require.Len(t, gaps, 2)
	assert.Equal(t, []string{"env-missing", "bin-missing"}, []string{gaps[0].ID, gaps[1].ID})
	assert.Equal(t, int64(1), ff.gapsCount("both"))

	// fallback(неготов, готов) → готов, предупреждение с именем неготового листа.
	gaps, warns = ready.Route("partial")
	assert.Empty(t, gaps)
	require.Len(t, warns, 1)
	assert.Equal(t, "bad1", warns[0].Leaf)
	assert.Equal(t, "auth-1", warns[0].ID)

	// fallback(неготов, неготов) → пробелы обоих.
	gaps, warns = ready.Route("broken")
	require.Len(t, gaps, 2)
	assert.Equal(t, []string{"bad1", "bad2"}, []string{gaps[0].Leaf, gaps[1].Leaf})
	assert.Empty(t, warns)

	// Общий лист двух маршрутов проверяется один раз.
	assert.Equal(t, int64(1), ff.gapsCount("ok"))
	assert.Equal(t, int64(1), ff.gapsCount("bad1"))
	assert.Equal(t, int64(1), ff.gapsCount("bad2"))

	// Неизвестный маршрут → пробел с пустым Leaf и ID "route".
	gaps, warns = ready.Route("missing")
	require.Len(t, gaps, 1)
	assert.Empty(t, gaps[0].Leaf)
	assert.Equal(t, "route", gaps[0].ID)
	assert.Empty(t, warns)

	// Непроверенный маршрут (не переданный в Check) не считается готовым.
	uncheckedReady := g.Check(context.Background(), []string{"partial"}, nil)
	gaps, warns = uncheckedReady.Route("bad2")
	require.Len(t, gaps, 1)
	assert.Equal(t, "bad2", gaps[0].Leaf)
	assert.Equal(t, "route", gaps[0].ID)
	assert.Empty(t, warns)
}

func TestLazyProbing(t *testing.T) {
	t.Parallel()
	ff := newFakeFactory()
	clk := newClock(1000)

	ff.driver("a").set("m",
		probeResult{limits: limitsWith("allowed", 20, ptr(int64(1100)))},
		probeResult{limits: limitsWith("allowed", 10, ptr(int64(1200)))},
	)
	ff.driver("b").set("m", probeResult{limits: limitsWith("allowed", 10, ptr(int64(1100)))})

	g, err := router.Compile([]router.Node{
		leafNode("a", 40),
		leafNode("b", 40),
		{Name: "root", Type: router.Fallback, Candidates: []string{"a", "b"}},
	}, router.Factories{"drv": ff.factory()})
	require.NoError(t, err)

	ready := g.Check(context.Background(), []string{"root"}, nil)
	r, err := router.New(g, ready, testSetup(), clk.now)
	require.NoError(t, err)

	model := func(router.Profile) string { return "m" }
	var picked []string
	attempt := func(p router.Profile) (*agent.Outcome, error) {
		picked = append(picked, p.Name)
		return &agent.Outcome{OK: true}, nil
	}

	// Три Run подряд: опрошен только a, один раз; b не опрашивался.
	for range 3 {
		out, err := r.Run(context.Background(), "root", model, attempt)
		require.NoError(t, err)
		assert.True(t, out.OK)
	}
	assert.Equal(t, []string{"a", "a", "a"}, picked)
	assert.Equal(t, 1, ff.driver("a").callCount())
	assert.Equal(t, 0, ff.driver("b").callCount())

	// Часы перешагнули ResetsAt окна a → второй опрос.
	clk.set(1100)
	_, err = r.Run(context.Background(), "root", model, attempt)
	require.NoError(t, err)
	assert.Equal(t, 2, ff.driver("a").callCount())

	// Outcome.Limits заменяет лимиты пары без дополнительного опроса.
	_, err = r.Run(context.Background(), "root", model, func(p router.Profile) (*agent.Outcome, error) {
		return &agent.Outcome{
			OK:     true,
			Limits: limitsWith("allowed", 70, ptr(int64(1300))), // остаток 30 < 40
		}, nil
	})
	require.NoError(t, err)
	assert.Equal(t, 2, ff.driver("a").callCount())

	// Следующий Run видит обновлённые лимиты a (ниже порога 40) без повторного опроса a и переходит на b.
	var next string
	_, err = r.Run(context.Background(), "root", model, func(p router.Profile) (*agent.Outcome, error) {
		next = p.Name
		return &agent.Outcome{OK: true}, nil
	})
	require.NoError(t, err)
	assert.Equal(t, "b", next)
	assert.Equal(t, 2, ff.driver("a").callCount())
	assert.Equal(t, 1, ff.driver("b").callCount())
}

func TestThresholdAndUnknownRemaining(t *testing.T) {
	t.Parallel()

	t.Run("ниже порога пропускается", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		ff.driver("a").set("m", probeResult{limits: limitsWith("allowed", 70, ptr(int64(2000)))}) // остаток 30 < 40
		ff.driver("b").set("m", probeResult{limits: limitsWith("allowed", 50, ptr(int64(2000)))}) // остаток 50 >= 40

		g, err := router.Compile([]router.Node{
			leafNode("a", 40),
			leafNode("b", 40),
			{Name: "root", Type: router.Fallback, Candidates: []string{"a", "b"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(context.Background(), []string{"root"}, nil), testSetup(), newClock(1000).now)
		require.NoError(t, err)

		var got string
		_, err = r.Run(context.Background(), "root", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
			got = p.Name
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.Equal(t, "b", got)
	})

	t.Run("статус rejected пропускается", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		ff.driver("a").set("m", probeResult{limits: limitsWith("rejected", 10, ptr(int64(2000)))})
		ff.driver("b").set("m", probeResult{limits: limitsWith("allowed", 10, ptr(int64(2000)))})

		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			leafNode("b", 0),
			{Name: "root", Type: router.Fallback, Candidates: []string{"a", "b"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(context.Background(), []string{"root"}, nil), testSetup(), newClock(1000).now)
		require.NoError(t, err)

		var got string
		_, err = r.Run(context.Background(), "root", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
			got = p.Name
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.Equal(t, "b", got)
	})

	t.Run("неизвестный остаток (nil или ошибка) остаётся на своём месте", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			res  probeResult
		}{
			{name: "nil limits", res: probeResult{limits: nil, err: nil}},
			{name: "ошибка опроса", res: probeResult{err: errors.New("probe failed")}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ff := newFakeFactory()
				ff.driver("a").set("m", tc.res)
				ff.driver("b").set("m", probeResult{limits: limitsWith("allowed", 10, ptr(int64(2000)))})

				g, err := router.Compile([]router.Node{
					leafNode("a", 50),
					leafNode("b", 50),
					{Name: "root", Type: router.Fallback, Candidates: []string{"a", "b"}},
				}, router.Factories{"drv": ff.factory()})
				require.NoError(t, err)

				r, err := router.New(g, g.Check(context.Background(), []string{"root"}, nil), testSetup(), newClock(1000).now)
				require.NoError(t, err)

				var got string
				_, err = r.Run(context.Background(), "root", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
					got = p.Name
					return &agent.Outcome{OK: true}, nil
				})
				require.NoError(t, err)
				assert.Equal(t, "a", got)
				assert.Equal(t, 1, ff.driver("a").callCount())
				assert.Equal(t, 0, ff.driver("b").callCount())
			})
		}
	})

	t.Run("MinRemaining 0 и остаток 0 со статусом allowed доступен", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		ff.driver("a").set("m", probeResult{limits: limitsWith("allowed", 100, ptr(int64(2000)))})
		ff.driver("b").set("m", probeResult{limits: limitsWith("allowed", 10, ptr(int64(2000)))})

		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			leafNode("b", 0),
			{Name: "root", Type: router.Fallback, Candidates: []string{"a", "b"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(context.Background(), []string{"root"}, nil), testSetup(), newClock(1000).now)
		require.NoError(t, err)

		var got string
		_, err = r.Run(context.Background(), "root", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
			got = p.Name
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.Equal(t, "a", got)
	})
}

func TestScopeRunAndScopeStage(t *testing.T) {
	t.Parallel()

	t.Run("ScopeRun держит текущий кандидат пока он доступен", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		clk := newClock(1000)

		ff.driver("a").set("m",
			probeResult{limits: limitsWith("allowed", 70, ptr(int64(1100)))}, // остаток 30 < 40
			probeResult{limits: limitsWith("allowed", 10, ptr(int64(1500)))}, // после сброса: 90 >= 40
		)
		ff.driver("b").set("m", probeResult{limits: limitsWith("allowed", 20, ptr(int64(1500)))})

		g, err := router.Compile([]router.Node{
			leafNode("a", 40),
			leafNode("b", 40),
			{Name: "root", Type: router.Fallback, Candidates: []string{"a", "b"}, Scope: router.ScopeRun},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(context.Background(), []string{"root"}, nil), testSetup(), clk.now)
		require.NoError(t, err)
		model := func(router.Profile) string { return "m" }

		// Первый Run: a ниже порога → выбран и закреплён b.
		var got string
		_, err = r.Run(context.Background(), "root", model, func(p router.Profile) (*agent.Outcome, error) {
			got = p.Name
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.Equal(t, "b", got)

		// У a наступил сброс, но b всё ещё доступен → ScopeRun остаётся на b.
		clk.set(1100)
		_, err = r.Run(context.Background(), "root", model, func(p router.Profile) (*agent.Outcome, error) {
			got = p.Name
			return &agent.Outcome{
				OK:     true,
				Limits: limitsWith("allowed", 80, ptr(int64(1500))), // опустили b ниже 40
			}, nil
		})
		require.NoError(t, err)
		assert.Equal(t, "b", got)

		// После того как b опустился ниже порога → выбор заново по порядку, возвращается a.
		_, err = r.Run(context.Background(), "root", model, func(p router.Profile) (*agent.Outcome, error) {
			got = p.Name
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.Equal(t, "a", got)
	})

	t.Run("ScopeStage возвращается на предпочтительный кандидат после сброса", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		clk := newClock(1000)

		ff.driver("a").set("m",
			probeResult{limits: limitsWith("allowed", 70, ptr(int64(1100)))}, // остаток 30 < 40
			probeResult{limits: limitsWith("allowed", 10, ptr(int64(1500)))}, // после сброса: 90 >= 40
		)
		ff.driver("b").set("m", probeResult{limits: limitsWith("allowed", 20, ptr(int64(1500)))})

		g, err := router.Compile([]router.Node{
			leafNode("a", 40),
			leafNode("b", 40),
			{Name: "root", Type: router.Fallback, Candidates: []string{"a", "b"}, Scope: router.ScopeStage},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(context.Background(), []string{"root"}, nil), testSetup(), clk.now)
		require.NoError(t, err)
		model := func(router.Profile) string { return "m" }

		var got string
		_, err = r.Run(context.Background(), "root", model, func(p router.Profile) (*agent.Outcome, error) {
			got = p.Name
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.Equal(t, "b", got)

		clk.set(1100)
		_, err = r.Run(context.Background(), "root", model, func(p router.Profile) (*agent.Outcome, error) {
			got = p.Name
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.Equal(t, "a", got)
	})
}

func TestFailover(t *testing.T) {
	t.Parallel()

	t.Run("rate_limit переключает на следующий кандидат", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			leafNode("b", 0),
			{Name: "root", Type: router.Fallback, Candidates: []string{"a", "b"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(context.Background(), []string{"root"}, nil), testSetup(), newClock(1000).now)
		require.NoError(t, err)

		var calls []string
		out, err := r.Run(context.Background(), "root", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
			calls = append(calls, p.Name)
			if p.Name == "a" {
				return &agent.Outcome{OK: false, Reason: "rate_limit"}, nil
			}
			return &agent.Outcome{OK: true, Result: &agent.Result{Text: "ok"}}, nil
		})
		require.NoError(t, err)
		assert.Equal(t, []string{"a", "b"}, calls)
		assert.True(t, out.OK)
	})

	for _, reason := range []string{"timeout", "auth", "other"} {
		t.Run("без failover при "+reason, func(t *testing.T) {
			t.Parallel()
			ff := newFakeFactory()
			g, err := router.Compile([]router.Node{
				leafNode("a", 0),
				leafNode("b", 0),
				{Name: "root", Type: router.Fallback, Candidates: []string{"a", "b"}},
			}, router.Factories{"drv": ff.factory()})
			require.NoError(t, err)

			r, err := router.New(g, g.Check(context.Background(), []string{"root"}, nil), testSetup(), newClock(1000).now)
			require.NoError(t, err)

			var calls []string
			out, err := r.Run(context.Background(), "root", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
				calls = append(calls, p.Name)
				return &agent.Outcome{OK: false, Reason: reason}, nil
			})
			require.NoError(t, err)
			assert.Equal(t, []string{"a"}, calls)
			assert.Equal(t, reason, out.Reason)
		})
	}

	t.Run("ошибка attempt прекращает Run без повтора", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			leafNode("b", 0),
			{Name: "root", Type: router.Fallback, Candidates: []string{"a", "b"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(context.Background(), []string{"root"}, nil), testSetup(), newClock(1000).now)
		require.NoError(t, err)

		boom := errors.New("boom")
		var calls []string
		_, err = r.Run(context.Background(), "root", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
			calls = append(calls, p.Name)
			return nil, boom
		})
		require.ErrorIs(t, err, boom)
		assert.Equal(t, []string{"a"}, calls)
	})

	t.Run("отмена ctx между попытками", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			leafNode("b", 0),
			{Name: "root", Type: router.Fallback, Candidates: []string{"a", "b"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(context.Background(), []string{"root"}, nil), testSetup(), newClock(1000).now)
		require.NoError(t, err)

		ctx, cancel := context.WithCancel(context.Background())
		var calls []string
		_, err = r.Run(ctx, "root", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
			calls = append(calls, p.Name)
			cancel()
			return &agent.Outcome{OK: false, Reason: "rate_limit"}, nil
		})
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, []string{"a"}, calls)
	})
}

func TestRouteExhaustion(t *testing.T) {
	t.Parallel()

	t.Run("все листья ниже порога — attempt не вызывается, ResetsAt ближайший", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		ff.driver("a").set("m", probeResult{limits: limitsWith("allowed", 80, ptr(int64(2500)))})
		ff.driver("b").set("m", probeResult{limits: limitsWith("allowed", 90, ptr(int64(1800)))})

		g, err := router.Compile([]router.Node{
			leafNode("a", 50),
			leafNode("b", 50),
			{Name: "root", Type: router.Fallback, Candidates: []string{"a", "b"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(context.Background(), []string{"root"}, nil), testSetup(), newClock(1000).now)
		require.NoError(t, err)

		called := false
		out, err := r.Run(context.Background(), "root", func(router.Profile) string { return "m" }, func(router.Profile) (*agent.Outcome, error) {
			called = true
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.False(t, called)
		assert.False(t, out.OK)
		assert.Equal(t, "rate_limit", out.Reason)
		require.NotNil(t, out.ResetsAt)
		assert.Equal(t, int64(1800), *out.ResetsAt)
	})

	t.Run("failover по всем — исход последней попытки с ближайшим ResetsAt", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			leafNode("b", 0),
			{Name: "root", Type: router.Fallback, Candidates: []string{"a", "b"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(context.Background(), []string{"root"}, nil), testSetup(), newClock(1000).now)
		require.NoError(t, err)

		out, err := r.Run(context.Background(), "root", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
			if p.Name == "a" {
				return &agent.Outcome{
					OK:       false,
					Reason:   "rate_limit",
					ResetsAt: ptr(int64(1400)),
				}, nil
			}
			return &agent.Outcome{
				OK:        false,
				Reason:    "rate_limit",
				ResetsAt:  ptr(int64(1900)),
				RateLimit: []byte(`{"from":"b"}`),
			}, nil
		})
		require.NoError(t, err)
		assert.False(t, out.OK)
		assert.Equal(t, "rate_limit", out.Reason)
		assert.Equal(t, `{"from":"b"}`, string(out.RateLimit))
		require.NotNil(t, out.ResetsAt)
		assert.Equal(t, int64(1400), *out.ResetsAt)
	})
}

func TestExhaustionDeadline(t *testing.T) {
	t.Parallel()

	t.Run("без ResetsAt лист не выбирается до конца роутера", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		clk := newClock(1000)

		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			{Name: "root", Type: router.Fallback, Candidates: []string{"a"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(context.Background(), []string{"root"}, nil), testSetup(), clk.now)
		require.NoError(t, err)
		model := func(router.Profile) string { return "m" }

		out, err := r.Run(context.Background(), "root", model, func(router.Profile) (*agent.Outcome, error) {
			return &agent.Outcome{OK: false, Reason: "rate_limit"}, nil
		})
		require.NoError(t, err)
		assert.Equal(t, "rate_limit", out.Reason)
		assert.Nil(t, out.ResetsAt)

		// Даже через сутки лист не выбирается и не переспрашивается.
		clk.set(1000 + 86400)
		called := false
		out, err = r.Run(context.Background(), "root", model, func(router.Profile) (*agent.Outcome, error) {
			called = true
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.False(t, called)
		assert.Equal(t, "rate_limit", out.Reason)
		assert.Equal(t, 1, ff.driver("a").callCount())
	})

	t.Run("с ResetsAt после срока снова опрашивается", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		clk := newClock(1000)
		ff.driver("a").set("m",
			probeResult{limits: limitsWith("allowed", 10, ptr(int64(5000)))},
			probeResult{limits: limitsWith("allowed", 5, ptr(int64(5000)))},
		)

		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			{Name: "root", Type: router.Fallback, Candidates: []string{"a"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(context.Background(), []string{"root"}, nil), testSetup(), clk.now)
		require.NoError(t, err)
		model := func(router.Profile) string { return "m" }

		_, err = r.Run(context.Background(), "root", model, func(router.Profile) (*agent.Outcome, error) {
			return &agent.Outcome{OK: false, Reason: "rate_limit", ResetsAt: ptr(int64(1200))}, nil
		})
		require.NoError(t, err)

		// До срока — не выбирается.
		clk.set(1199)
		called := false
		_, err = r.Run(context.Background(), "root", model, func(router.Profile) (*agent.Outcome, error) {
			called = true
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.False(t, called)
		assert.Equal(t, 1, ff.driver("a").callCount())

		// После срока — снова опрашивается и выбирается.
		clk.set(1200)
		out, err := r.Run(context.Background(), "root", model, func(router.Profile) (*agent.Outcome, error) {
			called = true
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.True(t, called)
		assert.True(t, out.OK)
		assert.Equal(t, 2, ff.driver("a").callCount())
	})

	t.Run("без Outcome.ResetsAt берётся ResetsAt окна с наибольшим UsedPercent", func(t *testing.T) {
		t.Parallel()
		ff := newFakeFactory()
		clk := newClock(1000)
		ff.driver("a").set("m",
			probeResult{limits: &agent.Limits{
				Status: ptr("allowed"),
				Windows: map[string]agent.Window{
					"five_hour": {UsedPercent: 40, ResetsAt: ptr(int64(1100))},
					"seven_day": {UsedPercent: 95, ResetsAt: ptr(int64(1600))},
				},
			}},
			probeResult{limits: limitsWith("allowed", 10, ptr(int64(3000)))},
		)

		g, err := router.Compile([]router.Node{
			leafNode("a", 0),
			{Name: "root", Type: router.Fallback, Candidates: []string{"a"}},
		}, router.Factories{"drv": ff.factory()})
		require.NoError(t, err)

		r, err := router.New(g, g.Check(context.Background(), []string{"root"}, nil), testSetup(), clk.now)
		require.NoError(t, err)
		model := func(router.Profile) string { return "m" }

		out, err := r.Run(context.Background(), "root", model, func(router.Profile) (*agent.Outcome, error) {
			return &agent.Outcome{OK: false, Reason: "rate_limit"}, nil
		})
		require.NoError(t, err)
		require.NotNil(t, out.ResetsAt)
		assert.Equal(t, int64(1600), *out.ResetsAt)

		// В 1100 (сброс менее загруженного окна) лист ещё исчерпан.
		clk.set(1100)
		called := false
		_, err = r.Run(context.Background(), "root", model, func(router.Profile) (*agent.Outcome, error) {
			called = true
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.False(t, called)
		assert.Equal(t, 1, ff.driver("a").callCount())

		// В 1600 (сброс окна с наибольшим UsedPercent) снова опрашивается и выбирается.
		clk.set(1600)
		out, err = r.Run(context.Background(), "root", model, func(router.Profile) (*agent.Outcome, error) {
			called = true
			return &agent.Outcome{OK: true}, nil
		})
		require.NoError(t, err)
		assert.True(t, called)
		assert.True(t, out.OK)
		assert.Equal(t, 2, ff.driver("a").callCount())
	})
}

func TestNestedFallback(t *testing.T) {
	t.Parallel()
	ff := newFakeFactory()
	clk := newClock(1000)

	g, err := router.Compile([]router.Node{
		leafNode("a", 0),
		leafNode("b", 0),
		leafNode("c", 0),
		{Name: "inner", Type: router.Fallback, Candidates: []string{"a", "b"}, Scope: router.ScopeRun},
		{Name: "outer", Type: router.Fallback, Candidates: []string{"inner", "c"}, Scope: router.ScopeRun},
	}, router.Factories{"drv": ff.factory()})
	require.NoError(t, err)

	r, err := router.New(g, g.Check(context.Background(), []string{"outer"}, nil), testSetup(), clk.now)
	require.NoError(t, err)
	model := func(router.Profile) string { return "m" }

	// Первый запуск: a и b дают rate_limit → переключение на c.
	var calls []string
	out, err := r.Run(context.Background(), "outer", model, func(p router.Profile) (*agent.Outcome, error) {
		calls = append(calls, p.Name)
		if p.Name == "a" || p.Name == "b" {
			return &agent.Outcome{OK: false, Reason: "rate_limit"}, nil
		}
		return &agent.Outcome{OK: true}, nil
	})
	require.NoError(t, err)
	assert.True(t, out.OK)
	assert.Equal(t, []string{"a", "b", "c"}, calls)

	// Следующий запуск сразу идёт на закреплённый c.
	var next string
	_, err = r.Run(context.Background(), "outer", model, func(p router.Profile) (*agent.Outcome, error) {
		next = p.Name
		return &agent.Outcome{OK: true}, nil
	})
	require.NoError(t, err)
	assert.Equal(t, "c", next)
}

func TestPerModelState(t *testing.T) {
	t.Parallel()
	ff := newFakeFactory()
	clk := newClock(1000)

	ff.driver("a").set("m1", probeResult{limits: limitsWith("allowed", 20, ptr(int64(2000)))})
	ff.driver("a").set("m2", probeResult{limits: limitsWith("allowed", 10, ptr(int64(2000)))})

	g, err := router.Compile([]router.Node{
		leafNode("a", 40),
		{Name: "root", Type: router.Fallback, Candidates: []string{"a"}},
	}, router.Factories{"drv": ff.factory()})
	require.NoError(t, err)

	r, err := router.New(g, g.Check(context.Background(), []string{"root"}, nil), testSetup(), clk.now)
	require.NoError(t, err)

	// Run 1 на m1: rate_limit исчерпывает пару (a, m1).
	out, err := r.Run(context.Background(), "root", func(router.Profile) string { return "m1" }, func(router.Profile) (*agent.Outcome, error) {
		return &agent.Outcome{OK: false, Reason: "rate_limit"}, nil
	})
	require.NoError(t, err)
	assert.Equal(t, "rate_limit", out.Reason)

	// Run 2 на m2: пара (a, m2) доступна и опрашивается отдельно; Outcome.Limits опускает только m2.
	var got string
	out, err = r.Run(context.Background(), "root", func(router.Profile) string { return "m2" }, func(p router.Profile) (*agent.Outcome, error) {
		got = p.Name
		return &agent.Outcome{
			OK:     true,
			Limits: limitsWith("allowed", 90, ptr(int64(2000))),
		}, nil
	})
	require.NoError(t, err)
	assert.True(t, out.OK)
	assert.Equal(t, "a", got)
	assert.Equal(t, []string{"m1", "m2"}, ff.driver("a").callModels())

	// Run 3 на m2: после Outcome.Limits пара (a, m2) ниже порога 40 → недоступна без нового опроса.
	called := false
	out, err = r.Run(context.Background(), "root", func(router.Profile) string { return "m2" }, func(router.Profile) (*agent.Outcome, error) {
		called = true
		return &agent.Outcome{OK: true}, nil
	})
	require.NoError(t, err)
	assert.False(t, called)
	assert.Equal(t, "rate_limit", out.Reason)
	assert.Equal(t, []string{"m1", "m2"}, ff.driver("a").callModels())
}

func TestConcurrencySingleProbeAndPin(t *testing.T) {
	t.Parallel()
	ff := newFakeFactory()
	clk := newClock(1000)

	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	var startedOnce sync.Once

	drvA := ff.driver("a")
	drvA.set("m", probeResult{limits: limitsWith("allowed", 10, ptr(int64(2000)))})
	drvA.onProbe = func(ctx context.Context, _ string) {
		startedOnce.Do(func() { close(probeStarted) })
		select {
		case <-releaseProbe:
		case <-ctx.Done():
		}
	}

	g, err := router.Compile([]router.Node{
		leafNode("a", 0),
		leafNode("b", 0),
		{Name: "root", Type: router.Fallback, Candidates: []string{"a", "b"}, Scope: router.ScopeRun},
	}, router.Factories{"drv": ff.factory()})
	require.NoError(t, err)

	r, err := router.New(g, g.Check(context.Background(), []string{"root"}, nil), testSetup(), clk.now)
	require.NoError(t, err)

	const workers = 8
	var arrived atomic.Int32
	allArrived := make(chan struct{})
	results := make([]string, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(idx int) {
			defer wg.Done()
			_, err := r.Run(context.Background(), "root", func(router.Profile) string {
				if arrived.Add(1) == workers {
					close(allArrived)
				}
				return "m"
			}, func(p router.Profile) (*agent.Outcome, error) {
				results[idx] = p.Name
				return &agent.Outcome{OK: true}, nil
			})
			errs[idx] = err
		}(i)
	}

	<-probeStarted
	<-allArrived
	close(releaseProbe)
	wg.Wait()

	assert.Equal(t, 1, drvA.callCount())
	assert.Equal(t, 0, ff.driver("b").callCount())
	for i := range workers {
		require.NoError(t, errs[i])
		assert.Equal(t, "a", results[i])
	}
}

func TestNewSkipsUnreadyLeafAndRequiresClock(t *testing.T) {
	t.Parallel()
	ff := newFakeFactory()
	ff.gapsByBin["bad"] = []drivers.Gap{{ID: "auth"}}

	g, err := router.Compile([]router.Node{
		leafNode("bad", 0),
		leafNode("ok", 0),
		{Name: "root", Type: router.Fallback, Candidates: []string{"bad", "ok"}},
	}, router.Factories{"drv": ff.factory()})
	require.NoError(t, err)

	ready := g.Check(context.Background(), []string{"root"}, nil)

	// nil-часы — ошибка New.
	_, err = router.New(g, ready, testSetup(), nil)
	require.Error(t, err)

	r, err := router.New(g, ready, testSetup(), newClock(1000).now)
	require.NoError(t, err)

	// Неготовый лист не создавался и не выбирается.
	assert.Equal(t, int64(0), ff.newCount("bad"))
	assert.Equal(t, int64(1), ff.newCount("ok"))

	var got string
	_, err = r.Run(context.Background(), "root", func(router.Profile) string { return "m" }, func(p router.Profile) (*agent.Outcome, error) {
		got = p.Name
		return &agent.Outcome{OK: true}, nil
	})
	require.NoError(t, err)
	assert.Equal(t, "ok", got)
}
