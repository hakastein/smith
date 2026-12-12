// Package prices — цены моделей для расчёта стоимости запусков и сессий. Каталог задаёт потребитель: из файла
// LiteLLM (Load), из его байтов (Parse) или скачав его (Fetch).
package prices

import "github.com/hakastein/smith/agent"

// Price — долларов за миллион токенов.
type Price struct {
	Input      float64 `json:"input" yaml:"input"`
	CacheRead  float64 `json:"cacheRead" yaml:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite" yaml:"cacheWrite"`
	// CacheWrite1h — запись в кэш на час; 0 — по CacheWrite.
	CacheWrite1h float64 `json:"cacheWrite1h,omitempty" yaml:"cacheWrite1h,omitempty"`
	Output       float64 `json:"output" yaml:"output"`
	// Above — порог входа вместе с кэшем; выше него действует Long.
	Above int64  `json:"above,omitempty" yaml:"above,omitempty"`
	Long  *Price `json:"long,omitempty" yaml:"long,omitempty"`
}

func (p Price) Cost(u agent.Usage) float64 {
	if p.Long != nil && u.InputTokens+u.CacheReadInputTokens+u.CacheCreationInputTokens > p.Above {
		p = *p.Long
	}
	hour := p.CacheWrite1h
	if hour == 0 {
		hour = p.CacheWrite
	}
	return (float64(u.InputTokens)*p.Input + float64(u.CacheReadInputTokens)*p.CacheRead +
		float64(u.CacheCreationInputTokens-u.CacheCreation1hInputTokens)*p.CacheWrite +
		float64(u.CacheCreation1hInputTokens)*hour + float64(u.OutputTokens)*p.Output) / 1e6
}

// Catalog — цены по имени модели.
type Catalog map[string]Price

// Cost возвращает цену usage модели model; nil — модели нет в каталоге.
func (c Catalog) Cost(model string, u agent.Usage) *float64 {
	p, ok := c[model]
	if !ok {
		return nil
	}
	cost := p.Cost(u)
	return &cost
}

// Total возвращает цену usage по моделям, названным через base; nil — хоть одной модели нет в каталоге. Известна
// лишь сумма запросов, поэтому ступень Long не применяется.
func (c Catalog) Total(usage map[string]agent.Usage, base func(model string) string) *float64 {
	total := 0.0
	for model, u := range usage {
		p, ok := c[base(model)]
		if !ok {
			return nil
		}
		p.Long = nil
		total += p.Cost(u)
	}
	return &total
}
