package prices_test

import (
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/prices"
)

func TestPriceCost(t *testing.T) {
	p := prices.Price{Input: 2, CacheRead: 0.1, CacheWrite: 2.5, Output: 10, Above: 1000,
		Long: &prices.Price{Input: 4, CacheRead: 0.2, CacheWrite: 5, Output: 15}}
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

func TestPriceCostHourCache(t *testing.T) {
	u := agent.Usage{CacheCreationInputTokens: 300, CacheCreation1hInputTokens: 100}
	for _, tc := range []struct {
		name  string
		price prices.Price
		want  float64
	}{
		{"своя цена часа", prices.Price{CacheWrite: 5, CacheWrite1h: 8}, (200*5 + 100*8) / 1e6},
		{"без цены часа", prices.Price{CacheWrite: 5}, 300 * 5 / 1e6},
	} {
		if got := tc.price.Cost(u); math.Abs(got-tc.want) > 1e-12 {
			t.Errorf("%s: %v, ждали %v", tc.name, got, tc.want)
		}
	}
}

func TestCatalog(t *testing.T) {
	c := prices.Catalog{"a": {Input: 1, Output: 2, Above: 10, Long: &prices.Price{Input: 100, Output: 100}}, "b": {Input: 3}}
	usage := map[string]agent.Usage{"a-high": {InputTokens: 1000, OutputTokens: 10}, "b": {InputTokens: 100}}
	base := func(model string) string { return strings.TrimSuffix(model, "-high") }
	if got := c.Total(usage, base); got == nil || math.Abs(*got-(1000*1+10*2+100*3)/1e6) > 1e-12 {
		t.Errorf("сумма %v", got)
	}
	usage["unknown"] = agent.Usage{InputTokens: 1}
	if got := c.Total(usage, base); got != nil {
		t.Errorf("сумма с моделью без цены: %v", *got)
	}
	if c.Cost("unknown", agent.Usage{InputTokens: 1}) != nil {
		t.Error("цена модели без цены")
	}
}

func TestParse(t *testing.T) {
	litellm := []byte(`{
		"claude-x": {"litellm_provider": "anthropic", "mode": "chat", "input_cost_per_token": 4e-06,
			"output_cost_per_token": 2e-05, "cache_read_input_token_cost": 2e-07,
			"cache_creation_input_token_cost": 5e-06, "cache_creation_input_token_cost_above_1hr": 8e-06},
		"gemini/gemini-x": {"litellm_provider": "gemini", "mode": "chat", "input_cost_per_token": 1e-06,
			"output_cost_per_token": 2e-06},
		"embed-x": {"litellm_provider": "openai", "mode": "embedding", "input_cost_per_token": 1e-06,
			"output_cost_per_token": 1e-06}
	}`)
	got, err := prices.Parse(litellm)
	if err != nil {
		t.Fatal(err)
	}
	want := prices.Catalog{
		"claude-x": {Input: 4, Output: 20, CacheRead: 0.2, CacheWrite: 5, CacheWrite1h: 8},
		"gemini-x": {Input: 1, Output: 2, CacheRead: 1, CacheWrite: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, ждали %+v", got, want)
	}
}
