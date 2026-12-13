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

// askTimeout ограничивает весь обмен с CLI: запуск, запрос и ответ.
const askTimeout = time.Minute

// Ask запускает CLI path с аргументами args и окружением env, пишет в его stdin строки lines и возвращает первую
// строку stdout, которую принял answer.
//
// stdin остаётся открытым до ответа: по EOF CLI может завершиться, не ответив. Получив ответ, Ask убивает группу
// процессов CLI. Пустой env — окружение текущего процесса. Ask возвращает ошибку, если CLI не запустился, закрыл
// вывод без принятой строки или не ответил за askTimeout.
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
