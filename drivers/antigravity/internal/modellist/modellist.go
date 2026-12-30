// Package modellist разбирает список моделей, который печатает `agy models`, и отвечает по нему, какие модели и усилия
// примет agy. В строке списка стоят ID модели, табуляция и название. Процесс запускает пакет antigravity.
package modellist

import (
	"errors"
	"slices"
	"strings"

	"github.com/hakastein/smith/drivers"
)

var effortLevels = []string{"low", "medium", "high", "xhigh", "max"}

func splitLevel(id string) (base, level string) {
	for _, l := range effortLevels {
		if b, ok := strings.CutSuffix(id, "-"+l); ok && b != "" {
			return b, l
		}
	}
	return id, ""
}

// Base возвращает имя модели из её ID без усилия: для gemini-4-neon-high это gemini-4-neon. ID без усилия возвращается
// как есть.
func Base(id string) string {
	base, _ := splitLevel(id)
	return base
}

// Check отвечает по stdout команды `agy models`, примет ли agy каждую модель и усилие из asked. Ответы возвращаются в
// порядке asked. Ошибка — в stdout нет ни одного ID.
func Check(stdout string, asked []drivers.Model) ([]drivers.ModelCheck, error) {
	ids, err := parse(stdout)
	if err != nil {
		return nil, err
	}
	out := make([]drivers.ModelCheck, len(asked))
	for i, m := range asked {
		out[i] = check(m, ids)
	}
	return out, nil
}

func parse(stdout string) ([]string, error) {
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
