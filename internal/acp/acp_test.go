package acp_test

import (
	"testing"

	"github.com/hakastein/smith/internal/acp"
)

func TestAllowed(t *testing.T) {
	allow := []string{"git log", "notes post"}
	for command, want := range map[string]bool{
		"git log --oneline -1":   true,
		"git  log":               true,
		"notes post текст":       true,
		"git":                    false,
		"git logs":               false,
		"git push":               false,
		"git log; rm -rf /tmp/x": false,
		"git log && touch x":     false,
		"git log | sh":           false,
		"git log $(touch x)":     false,
		"git log `touch x`":      false,
		"git log > /tmp/x":       false,
		"git log\ntouch x":       false,
		"":                       false,
	} {
		if got := acp.Allowed(command, allow); got != want {
			t.Errorf("Allowed(%q) = %v, want %v", command, got, want)
		}
	}
}
