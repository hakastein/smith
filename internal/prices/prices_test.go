package prices_test

import (
	"math"
	"strings"
	"testing"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/internal/prices"
)

func same(model string) string { return model }

func TestLookup(t *testing.T) {
	if _, ok := prices.Lookup("gemini-4-neon", nil); !ok {
		t.Error("модели Google в справочнике нет под именем без префикса провайдера")
	}
	own := map[string]drivers.Price{"gemini-4-neon": {Input: 1}, "local": {Input: 2}}
	if p, _ := prices.Lookup("gemini-4-neon", own); p.Input != 1 {
		t.Errorf("своя цена не перекрыла справочник: %+v", p)
	}
	if _, ok := prices.Lookup("local", own); !ok {
		t.Error("своей модели нет")
	}
	if _, ok := prices.Lookup("no-such-model", own); ok {
		t.Error("цена неизвестной модели")
	}
}

func TestTotal(t *testing.T) {
	own := map[string]drivers.Price{"a": {Input: 1, Output: 2, Above: 10, Long: &drivers.Price{Input: 100, Output: 100}}, "b": {Input: 3}}
	usage := map[string]agent.Usage{"a-high": {InputTokens: 1000, OutputTokens: 10}, "b": {InputTokens: 100}}
	base := func(model string) string { return strings.TrimSuffix(model, "-high") }
	if got := prices.Total(usage, own, base); got == nil || math.Abs(*got-(1000*1+10*2+100*3)/1e6) > 1e-12 {
		t.Errorf("сумма %v", got)
	}
	usage["unknown"] = agent.Usage{InputTokens: 1}
	if got := prices.Total(usage, own, same); got != nil {
		t.Errorf("цена при модели без цены: %v", *got)
	}
}
