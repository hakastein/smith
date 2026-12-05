package stages_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/hakastein/smith/stages"
)

func plan(waves ...stages.Wave) stages.Plan {
	return stages.Plan{Driver: "codex", Levels: map[string][]stages.Level{"codex": {{Model: "m", Effort: "low"}}}, Waves: waves}
}

func wave(names ...string) stages.Wave {
	w := stages.Wave{}
	for _, n := range names {
		w.Stages = append(w.Stages, stages.Stage{Name: n, Level: 1})
	}
	return w
}

func TestCheck_RefusesBadNamesRepeatsAndLevelsOutsideTheLadder(t *testing.T) {
	if err := plan(wave("a", "b"), wave("c")).Check(); err != nil {
		t.Fatalf("верный план: %v", err)
	}
	bad := map[string]stages.Plan{
		"имя":         plan(wave("A")),
		"повтор":      plan(wave("a"), wave("a")),
		"пустая":      plan(stages.Wave{}),
		"ступень":     plan(stages.Wave{Stages: []stages.Stage{{Name: "a", Level: 2}}}),
		"нет ступени": plan(stages.Wave{Stages: []stages.Stage{{Name: "a"}}}),
		"драйвер":     plan(stages.Wave{Stages: []stages.Stage{{Name: "a", Level: 1, Driver: "claude"}}}),
	}
	for name, p := range bad {
		if p.Check() == nil {
			t.Errorf("%s: план принят", name)
		}
	}
}

// Этапы волны идут одновременно: каждый ждёт, пока начнутся все, а следующая волна видит их результаты.
func TestRun_StagesOfAWaveRunAtOnceAndTheNextWaveSeesThem(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(2)
	var seen []string
	done, err := stages.Run(t.Context(), plan(wave("a", "b"), wave("c")), stages.Hooks[string]{
		Run: func(ctx context.Context, s stages.Stage, done map[string]string, _ func()) (string, error) {
			if s.Name == "c" {
				seen = slices.Sorted(func(yield func(string) bool) {
					for k := range done {
						if !yield(k) {
							return
						}
					}
				})
				return "c", nil
			}
			wg.Done()
			wg.Wait()
			return s.Name, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(seen, []string{"a", "b"}) || done["c"] != "c" || done["a"] != "a" {
		t.Fatalf("результаты %v, этап c видел %v", done, seen)
	}
}

// Ошибка этапа отменяет этапы волны после него, этап до него доходит до конца, и прогон кончается на нём.
func TestRun_FailureCancelsOnlyLaterStagesOfTheWave(t *testing.T) {
	failed := errors.New("сбой")
	release := make(chan struct{})
	var canceled bool
	var ran []string
	var mu sync.Mutex
	done, err := stages.Run(t.Context(), plan(wave("a", "b", "c"), wave("d")), stages.Hooks[string]{
		Run: func(ctx context.Context, s stages.Stage, _ map[string]string, _ func()) (string, error) {
			mu.Lock()
			ran = append(ran, s.Name)
			mu.Unlock()
			switch s.Name {
			case "a":
				<-release
				return "a", nil
			case "b":
				defer close(release)
				return "", failed
			default:
				<-ctx.Done()
				canceled = stages.IsCanceled(ctx)
				return "", ctx.Err()
			}
		}})
	var f *stages.Failed
	if !errors.As(err, &f) || f.Stage != "b" || !errors.Is(err, failed) {
		t.Fatalf("ошибка прогона %v", err)
	}
	// c отменён: не запущен вовсе или запущен и отменён прогоном.
	if done["a"] != "a" || slices.Contains(ran, "c") && !canceled || slices.Contains(ran, "d") {
		t.Fatalf("результаты %v, c отменён прогоном %v, запущены %v", done, canceled, ran)
	}
}

func TestRun_SkippedStageDoesNotRunAndRedoSeesTheWholeWave(t *testing.T) {
	var runs []string
	var mu sync.Mutex
	done, err := stages.Run(t.Context(), plan(wave("a", "b", "skip")), stages.Hooks[int]{
		Run: func(_ context.Context, s stages.Stage, done map[string]int, _ func()) (int, error) {
			mu.Lock()
			runs = append(runs, s.Name)
			mu.Unlock()
			if s.Name == "b" {
				return done["a"] + 10, nil
			}
			return 1, nil
		},
		Skip: func(s stages.Stage, _ map[string]int) bool { return s.Name == "skip" },
		Redo: func(s stages.Stage, done map[string]int) bool { return s.Name == "b" && done["b"] == 10 },
	})
	if err != nil {
		t.Fatal(err)
	}
	// Первый запуск b не видит a своей волны, повтор видит.
	if done["b"] != 11 || slices.Contains(runs, "skip") {
		t.Fatalf("результаты %v, запуски %v", done, runs)
	}
}

// С ведущим остальные этапы волны начинаются, только когда модель начала ему отвечать.
func TestRun_LeadStartsTheRestWhenTheModelResponds(t *testing.T) {
	responded := make(chan struct{})
	var startedEarly bool
	w := wave("lead", "rest")
	w.Lead = true
	_, err := stages.Run(t.Context(), plan(w), stages.Hooks[string]{
		Run: func(_ context.Context, s stages.Stage, _ map[string]string, ready func()) (string, error) {
			if s.Name == "rest" {
				select {
				case <-responded:
				default:
					startedEarly = true
				}
				return "", nil
			}
			close(responded)
			ready()
			return "", nil
		}})
	if err != nil || startedEarly {
		t.Fatalf("ошибка %v, остальные начались до ответа ведущему: %v", err, startedEarly)
	}
}

func TestRun_LeadFailingBeforeTheAnswerCancelsTheRestUnrun(t *testing.T) {
	var restRan bool
	w := wave("lead", "rest")
	w.Lead = true
	_, err := stages.Run(t.Context(), plan(w), stages.Hooks[string]{
		Run: func(_ context.Context, s stages.Stage, _ map[string]string, _ func()) (string, error) {
			if s.Name == "rest" {
				restRan = true
				return "", nil
			}
			return "", errors.New("сбой")
		}})
	var f *stages.Failed
	if !errors.As(err, &f) || f.Stage != "lead" || restRan {
		t.Fatalf("ошибка %v, остальные запущены %v", err, restRan)
	}
}
