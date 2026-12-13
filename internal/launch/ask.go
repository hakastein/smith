package launch

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"github.com/hakastein/smith/agent"
)

const askTimeout = time.Minute

// Ask — строка stdout, которую принял answer. CLI на EOF stdin может выйти раньше ответа, поэтому stdin не
// закрывается, а после ответа убивается вся группа процессов.
func Ask(ctx context.Context, path string, args, env []string, lines []string, answer func(line []byte) bool) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = env
	agent.Group(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer cmd.Wait()
	defer cancel()
	for _, line := range lines {
		if _, err := fmt.Fprintln(stdin, line); err != nil {
			return nil, err
		}
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		if answer(scanner.Bytes()) {
			return append([]byte(nil), scanner.Bytes()...), nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New(path + " закрыл вывод без ответа")
}
