package stages

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// Hooks — работа потребителя на этапах прогона; R — результат этапа.
type Hooks[R any] struct {
	// Run выполняет этап s. done — результаты этапов прошлых волн. ready — модель начала отвечать этапу: ведущий волны
	// зовёт его, чтобы начались остальные; у остальных этапов и без ведущего — ничего не делает, и звать его можно
	// не звать. Отменённый контекст этапа несёт причину *Canceled (context.Cause).
	Run func(ctx context.Context, s Stage, done map[string]R, ready func()) (R, error)
	// Skip — не нужен ли этап по результатам прошлых волн; nil — нужен всегда.
	Skip func(s Stage, done map[string]R) bool
	// Redo — повторить ли этап после его волны: done — уже с результатами всей волны, и повтор их видит; nil — не
	// повторять.
	Redo func(s Stage, done map[string]R) bool
}

// Canceled — причина отмены этапа: прогон закончился на этапе By той же волны.
type Canceled struct{ By string }

func (c *Canceled) Error() string {
	return fmt.Sprintf("этап отменён: прогон закончился на этапе %s", c.By)
}

// Failed — прогон закончился сбоем этапа Stage.
type Failed struct {
	Stage string
	Err   error
}

func (f *Failed) Error() string { return fmt.Sprintf("этап %s: %v", f.Stage, f.Err) }
func (f *Failed) Unwrap() error { return f.Err }

// Run проходит волны плана p и отдаёт результаты этапов по именам. Этапы волны идут одновременно. Ошибка этапа
// отменяет этапы волны после него с причиной *Canceled: прогон закончится на нём, и их итог не нужен. Этапы до него
// доходят до конца, и прогон заканчивается на первом по порядку волны этапе с ошибкой — *Failed; результаты
// закончившихся этапов отдаются и тогда. Отмена ctx заканчивает прогон ошибкой ctx.
func Run[R any](ctx context.Context, p Plan, h Hooks[R]) (map[string]R, error) {
	done := map[string]R{}
	for _, w := range p.Waves {
		var wave []Stage
		for _, s := range w.Stages {
			if h.Skip == nil || !h.Skip(s, done) {
				wave = append(wave, s)
			}
		}
		if len(wave) == 0 {
			continue
		}
		results, errs := runWave(ctx, wave, w.Lead, h, done)
		if err := ctx.Err(); err != nil {
			return done, err
		}
		for i, s := range wave {
			if errs[i] == nil {
				done[s.Name] = results[i]
			}
		}
		for i, s := range wave {
			if errs[i] != nil {
				return done, &Failed{Stage: s.Name, Err: errs[i]}
			}
		}
		for _, s := range wave {
			if h.Redo == nil || !h.Redo(s, done) {
				continue
			}
			r, err := h.Run(ctx, s, done, func() {})
			if ctx.Err() != nil {
				return done, ctx.Err()
			}
			if err != nil {
				return done, &Failed{Stage: s.Name, Err: err}
			}
			done[s.Name] = r
		}
	}
	return done, nil
}

// runWave — этапы wave одновременно; с lead первый этап ведущий. Отдаёт результаты и ошибки по этапам.
func runWave[R any](ctx context.Context, wave []Stage, lead bool, h Hooks[R], done map[string]R) ([]R, []error) {
	n := len(wave)
	results, errs := make([]R, n), make([]error, n)
	ctxs, cancels := make([]context.Context, n), make([]context.CancelCauseFunc, n)
	for i := range n {
		ctxs[i], cancels[i] = context.WithCancelCause(ctx)
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	start := func(i int, ready func(), finished func()) {
		wg.Go(func() {
			defer finished()
			defer cancels[i](nil)
			var r R
			err := context.Cause(ctxs[i])
			if err == nil {
				r, err = h.Run(ctxs[i], wave[i], done, ready)
			}
			mu.Lock()
			defer mu.Unlock()
			results[i], errs[i] = r, err
			if err != nil {
				for j := i + 1; j < n; j++ {
					cancels[j](&Canceled{By: wave[i].Name})
				}
			}
		})
	}
	first := 0
	if lead && n > 1 {
		responding, finished := make(chan struct{}), make(chan struct{})
		var once sync.Once
		start(0, func() { once.Do(func() { close(responding) }) }, func() { close(finished) })
		select {
		case <-responding:
		case <-finished:
		case <-ctx.Done():
		}
		first = 1
	}
	for i := first; i < n; i++ {
		start(i, func() {}, func() {})
	}
	wg.Wait()
	return results, errs
}

// IsCanceled — отменён ли контекст этапа ctx прогоном: прогон закончился на другом этапе волны.
func IsCanceled(ctx context.Context) bool {
	var c *Canceled
	return errors.As(context.Cause(ctx), &c)
}
