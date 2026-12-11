package drivers_test

import (
	"math"
	"testing"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
)

func TestPriceCost(t *testing.T) {
	p := drivers.Price{Input: 2, CacheRead: 0.1, CacheWrite: 2.5, Output: 10, Above: 1000,
		Long: &drivers.Price{Input: 4, CacheRead: 0.2, CacheWrite: 5, Output: 15}}
	for _, tc := range []struct {
		name  string
		usage agent.Usage
		want  float64
	}{
		{"короткий", agent.Usage{InputTokens: 400, CacheReadInputTokens: 500, CacheCreationInputTokens: 100, OutputTokens: 50},
			(400*2 + 500*0.1 + 100*2.5 + 50*10) / 1e6},
		{"длинный", agent.Usage{InputTokens: 400, CacheReadInputTokens: 500, CacheCreationInputTokens: 101, OutputTokens: 50},
			(400*4 + 500*0.2 + 101*5 + 50*15) / 1e6},
	} {
		if got := p.Cost(tc.usage); math.Abs(got-tc.want) > 1e-12 {
			t.Errorf("%s: %v, ждали %v", tc.name, got, tc.want)
		}
	}
}
