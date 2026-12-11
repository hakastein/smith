package redact_test

import (
	"bytes"
	"testing"

	"github.com/hakastein/smith/redact"
)

func TestMask(t *testing.T) {
	t.Setenv("SMITH_TEST_TOKEN", "s3cr3t-value")
	data := []byte("\x00\x01s3cr3t-value\xff\"s3cr3t-value\"")
	masked := redact.Mask(data)
	if len(masked) != len(data) {
		t.Fatalf("длина %d, ждали %d", len(masked), len(data))
	}
	if bytes.Contains(masked, []byte("s3cr3t-value")) {
		t.Fatalf("секрет остался: %q", masked)
	}
	if !bytes.HasPrefix(masked, []byte("\x00\x01")) || !bytes.Contains(masked, []byte("\xff\"")) {
		t.Fatalf("байты вокруг секрета изменились: %q", masked)
	}
}
