package prices

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// LiteLLM — адрес справочника цен LiteLLM.
const LiteLLM = "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json"

// Fetch скачивает справочник LiteLLM с url и возвращает его байты.
func Fetch(ctx context.Context, client *http.Client, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

// Load читает справочник LiteLLM из файла path.
func Load(path string) (Catalog, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

var (
	providers = map[string]bool{"openai": true, "anthropic": true, "gemini": true}
	modes     = map[string]bool{"chat": true, "responses": true}
	threshold = regexp.MustCompile(`^input_cost_per_token_above_(\d+)k_tokens$`)
)

// Parse возвращает цены чат-моделей OpenAI, Anthropic и Google из байтов справочника LiteLLM.
func Parse(litellm []byte) (Catalog, error) {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(litellm, &all); err != nil {
		return nil, err
	}
	out := Catalog{}
	prefixed := map[string]bool{}
	for key, raw := range all {
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil {
			continue
		}
		provider, _ := m["litellm_provider"].(string)
		mode, _ := m["mode"].(string)
		if !providers[provider] || !modes[mode] {
			continue
		}
		p, ok := price(m)
		if !ok {
			continue
		}
		// У Google модели названы с префиксом провайдера, а CLI их зовёт без него.
		name, cut := strings.CutPrefix(key, provider+"/")
		if _, taken := out[name]; taken && cut && !prefixed[name] {
			continue
		}
		out[name], prefixed[name] = p, cut
	}
	return out, nil
}

// Без цены кэша вход из кэша и запись в кэш стоят как вход.
func price(m map[string]any) (Price, bool) {
	input, ok := perMillion(m, "input_cost_per_token")
	if !ok {
		return Price{}, false
	}
	output, ok := perMillion(m, "output_cost_per_token")
	if !ok {
		return Price{}, false
	}
	write := or(m, "cache_creation_input_token_cost", input)
	p := Price{Input: input, Output: output, CacheRead: or(m, "cache_read_input_token_cost", input),
		CacheWrite: write, CacheWrite1h: or(m, "cache_creation_input_token_cost_above_1hr", 0)}
	for field := range m {
		match := threshold.FindStringSubmatch(field)
		if match == nil {
			continue
		}
		k, _ := strconv.ParseInt(match[1], 10, 64)
		suffix := "_above_" + match[1] + "k_tokens"
		long := or(m, "input_cost_per_token"+suffix, input)
		p.Above = k * 1000
		p.Long = &Price{Input: long, Output: or(m, "output_cost_per_token"+suffix, output),
			CacheRead: or(m, "cache_read_input_token_cost"+suffix, long), CacheWrite: or(m, "cache_creation_input_token_cost"+suffix, long),
			CacheWrite1h: or(m, "cache_creation_input_token_cost_above_1hr"+suffix, 0)}
	}
	return p, true
}

func perMillion(m map[string]any, field string) (float64, bool) {
	v, ok := m[field].(float64)
	if !ok {
		return 0, false
	}
	return math.Round(v*1e12) / 1e6, true
}

func or(m map[string]any, field string, fallback float64) float64 {
	if v, ok := perMillion(m, field); ok {
		return v
	}
	return fallback
}
