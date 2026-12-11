// Package prices — снимок цен LiteLLM, обновляется через `make prices`.
package prices

import (
	_ "embed"
	"encoding/json"
	"sync"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/drivers"
)

//go:embed prices.json
var data []byte

var catalog = sync.OnceValue(func() map[string]drivers.Price {
	var out map[string]drivers.Price
	if err := json.Unmarshal(data, &out); err != nil {
		panic("prices.json: " + err.Error())
	}
	return out
})

func Lookup(model string, own map[string]drivers.Price) (drivers.Price, bool) {
	if p, ok := own[model]; ok {
		return p, true
	}
	p, ok := catalog()[model]
	return p, ok
}

// Известна лишь сумма запросов, поэтому ступень Long неприменима и обнуляется.
func Total(usage map[string]agent.Usage, own map[string]drivers.Price, base func(model string) string) *float64 {
	total := 0.0
	for model, u := range usage {
		p, ok := Lookup(base(model), own)
		if !ok {
			return nil
		}
		p.Long = nil
		total += p.Cost(u)
	}
	return &total
}
