package antigravity

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/hakastein/smith/drivers"
)

func parseModels(stdout string) ([]string, error) {
	var ids []string
	for line := range strings.Lines(stdout) {
		line = strings.TrimRight(line, "\r\n")
		id, _, ok := strings.Cut(line, "\t")
		if !ok || id == "" {
			continue
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, errors.New("agy models не вернул ни одной модели")
	}
	return ids, nil
}

func check(m drivers.Model, ids []string) drivers.ModelCheck {
	exact := slices.Contains(ids, m.Name)
	if exact {
		_, level := splitLevel(m.Name)
		if level != "" {
			if m.Effort == "" || m.Effort == level {
				return drivers.ModelCheck{}
			}
			return drivers.ModelCheck{Refused: drivers.RefusedEffort, Offered: []string{level}}
		}
		if m.Effort == "" {
			return drivers.ModelCheck{}
		}
	}

	levels := map[string]bool{}
	for _, id := range ids {
		base, level := splitLevel(id)
		if base == m.Name && level != "" {
			levels[level] = true
		}
	}
	if len(levels) > 0 || exact {
		// Собираем Offered по effortLevels, потому что agy печатает уровни вразнобой.
		var offered []string
		for _, l := range effortLevels {
			if levels[l] {
				offered = append(offered, l)
			}
		}
		if m.Effort == "" || slices.Contains(offered, m.Effort) {
			return drivers.ModelCheck{}
		}
		return drivers.ModelCheck{Refused: drivers.RefusedEffort, Offered: offered}
	}

	var bases []string
	seen := map[string]bool{}
	for _, id := range ids {
		base, _ := splitLevel(id)
		if !seen[base] {
			seen[base] = true
			bases = append(bases, base)
		}
	}
	return drivers.ModelCheck{Refused: drivers.RefusedModel, Offered: bases}
}

// CheckModels спрашивает у agy из settings с окружением env (nil — окружение процесса), примет ли он каждую модель и
// усилие из models под текущим входом. Ответы возвращаются в порядке models.
//
// Все модели проверяются за один запуск `agy models` с пределом в минуту. CheckModels не тратит токенов. Из settings
// берутся только Bin и Args. Усилие задаётся отдельно (gemini-4-neon и high) или в полном ID (gemini-4-neon-high); к
// полному ID подходит только его собственное усилие. При RefusedModel в Offered — имена без усилий.
//
// Ошибка — agy не запустился, не ответил за минуту, вышел с ненулевым кодом (так он отвечает без входа) или не назвал
// ни одной модели. При ошибке ответов нет ни по одной модели.
func CheckModels(ctx context.Context, settings drivers.Settings, env []string, models []drivers.Model) ([]drivers.ModelCheck, error) {
	data, err := query(ctx, settings, env, "models")
	if err != nil {
		return nil, err
	}
	ids, err := parseModels(string(data))
	if err != nil {
		return nil, err
	}
	out := make([]drivers.ModelCheck, len(models))
	for i, m := range models {
		out[i] = check(m, ids)
	}
	return out, nil
}
