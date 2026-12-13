package launch

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os/exec"

	"github.com/hakastein/smith/agent"
)

// Request запускает cmd, пишет в его stdin сообщения request по одному в строке и возвращает первую строку stdout,
// для которой isResponse вернул true. Так драйверы обращаются к CLI с построчным протоколом: control-запросам
// stream-json, JSON-RPC.
//
// stdin остаётся открытым до ответа: по EOF CLI может завершиться, не ответив. Получив ответ, Request убивает
// группу процессов cmd. cmd.Env nil — окружение текущего процесса, cmd.Timeout ограничивает весь обмен. Ошибка —
// cmd не запустился, закрыл stdout без ответа или не ответил за cmd.Timeout.
func Request(ctx context.Context, cmd agent.Command, request []string, isResponse func(line []byte) bool) ([]byte, error) {
	if cmd.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cmd.Timeout)
		defer cancel()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c := exec.CommandContext(ctx, cmd.Path, cmd.Argv...)
	c.Env, c.Dir = cmd.Env, cmd.Dir
	agent.Group(c)
	stdin, err := c.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := c.Start(); err != nil {
		return nil, err
	}
	defer c.Wait()
	defer cancel()
	for _, message := range request {
		if _, err := fmt.Fprintln(stdin, message); err != nil {
			return nil, err
		}
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		if isResponse(scanner.Bytes()) {
			return append([]byte(nil), scanner.Bytes()...), nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New(cmd.Path + " закрыл stdout без ответа")
}
