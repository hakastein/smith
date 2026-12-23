package agent_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/hakastein/smith/agent"
)

type discard struct{}

func (discard) Write(*agent.Event) {}
func (discard) Raw([]byte)         {}
func (discard) End()               {}

func closed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// Ответ модели открывает волну, а этап, так и не дошедший до ответа, не вешает ждущего.
func TestRespondingOnStartOrEnd(t *testing.T) {
	started := agent.NewTelemetry("started", nil, nil, t.TempDir(), discard{}, nil)
	started.Accept(&agent.Event{Kind: "system", Note: "init"})
	if closed(started.Responding()) {
		t.Fatal("Responding закрыт до ответа модели")
	}
	started.Accept(&agent.Event{Kind: "stream_event", Start: true})
	if !closed(started.Responding()) {
		t.Fatal("Responding не закрыт началом ответа")
	}
	started.Close()

	silent := agent.NewTelemetry("silent", nil, nil, t.TempDir(), discard{}, nil)
	silent.Close()
	if !closed(silent.Responding()) {
		t.Fatal("Responding не закрыт концом этапа без ответа")
	}
}

// Слова команды, которые не удалось проверить на диске, не мешают ни закончить этап, ни назвать прочитанные файлы.
func TestFinishListsOnlyAccessibleFiles(t *testing.T) {
	cwd := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(cwd, "read.go"), nil, 0o600))
	closedDir := filepath.Join(cwd, "closed")
	require.NoError(t, os.Mkdir(closedDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(closedDir, "secret.go"), nil, 0o600))
	require.NoError(t, os.Chmod(closedDir, 0))
	t.Cleanup(func() { _ = os.Chmod(closedDir, 0o700) })

	for name, word := range map[string]string{
		"нет прав":             filepath.Join(closedDir, "secret.go"),
		"слишком длинное имя":  strings.Repeat("x", 5000),
		"нулевой байт":         "a\x00b",
		"нет файла":            "missing.go",
		"файл в роли каталога": "read.go/child",
	} {
		t.Run(name, func(t *testing.T) {
			if name == "нет прав" && os.Geteuid() == 0 {
				t.Skip("root читает закрытый каталог")
			}
			var out bytes.Buffer
			tel := agent.NewTelemetry("logic", nil, nil, cwd, discard{}, slog.New(slog.NewJSONHandler(&out, nil)))
			tel.Accept(&agent.Event{Turn: &agent.Turn{Blocks: []agent.Block{{
				Call: &agent.Call{Name: "Bash", Command: "cat " + word + " read.go"},
			}}}})
			tel.Finish(&agent.Outcome{OK: true})

			var files []string
			for dec := json.NewDecoder(&out); dec.More(); {
				var record struct{ Files []string }
				require.NoError(t, dec.Decode(&record))
				files = append(files, record.Files...)
			}
			require.Equal(t, []string{"read.go"}, files)
		})
	}
}
