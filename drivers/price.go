package drivers

import "github.com/hakastein/smith/agent"

// Долларов за миллион токенов.
type Price struct {
	Input      float64 `json:"input" yaml:"input"`
	CacheRead  float64 `json:"cacheRead" yaml:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite" yaml:"cacheWrite"`
	Output     float64 `json:"output" yaml:"output"`
	// Above — порог входа вместе с кэшем; выше него действует Long.
	Above int64  `json:"above,omitempty" yaml:"above,omitempty"`
	Long  *Price `json:"long,omitempty" yaml:"long,omitempty"`
}

func (p Price) Cost(u agent.Usage) float64 {
	if p.Long != nil && u.InputTokens+u.CacheReadInputTokens+u.CacheCreationInputTokens > p.Above {
		p = *p.Long
	}
	return (float64(u.InputTokens)*p.Input + float64(u.CacheReadInputTokens)*p.CacheRead +
		float64(u.CacheCreationInputTokens)*p.CacheWrite + float64(u.OutputTokens)*p.Output) / 1e6
}
