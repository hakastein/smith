// Команда gen пишет в файл из аргумента цены чат-моделей OpenAI, Anthropic и Google из справочника LiteLLM.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/hakastein/smith/drivers"
)

const source = "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json"

var (
	providers = map[string]bool{"openai": true, "anthropic": true, "gemini": true}
	modes     = map[string]bool{"chat": true, "responses": true}
	threshold = regexp.MustCompile(`^input_cost_per_token_above_(\d+)k_tokens$`)
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: gen <prices.json>")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(path string) error {
	resp, err := http.Get(source)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", source, resp.Status)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(body, &all); err != nil {
		return err
	}
	out := map[string]drivers.Price{}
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
	text, err := json.MarshalIndent(out, "", "\t")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(text, '\n'), 0o666)
}

// Без цены кэша вход из кэша и запись в кэш стоят как вход.
func price(m map[string]any) (drivers.Price, bool) {
	input, ok := perMillion(m, "input_cost_per_token")
	if !ok {
		return drivers.Price{}, false
	}
	output, ok := perMillion(m, "output_cost_per_token")
	if !ok {
		return drivers.Price{}, false
	}
	p := drivers.Price{Input: input, Output: output, CacheRead: or(m, "cache_read_input_token_cost", input),
		CacheWrite: or(m, "cache_creation_input_token_cost", input)}
	for field := range m {
		match := threshold.FindStringSubmatch(field)
		if match == nil {
			continue
		}
		k, _ := strconv.ParseInt(match[1], 10, 64)
		suffix := "_above_" + match[1] + "k_tokens"
		long := or(m, "input_cost_per_token"+suffix, input)
		p.Above = k * 1000
		p.Long = &drivers.Price{Input: long, Output: or(m, "output_cost_per_token"+suffix, output),
			CacheRead: or(m, "cache_read_input_token_cost"+suffix, long), CacheWrite: or(m, "cache_creation_input_token_cost"+suffix, long)}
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
