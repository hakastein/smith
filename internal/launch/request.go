package launch

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os/exec"

	"github.com/hakastein/smith/agent"
)

// Dialog запускает cmd, пишет в его stdin сообщения request, по одному в строке, и передаёт каждую строку stdout в
// reply. Сообщения more, которые вернул reply, Dialog дописывает в stdin. Обмен кончается, когда reply вернул done или
// ошибку; тогда Dialog убивает группу процессов cmd.
//
// cmd.Env nil — окружение текущего процесса; cmd.Timeout ограничивает весь обмен, 0 — без предела. Ошибка — cmd не
// запустился, закрыл stdout до завершения, не ответил вовремя или reply вернул ошибку.
func Dialog(ctx context.Context, cmd agent.Command, request []string, reply func(line []byte) (more []string, done bool, err error)) error {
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
		return err
	}
	stdout, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	if err := c.Start(); err != nil {
		return err
	}
	defer c.Wait()
	defer cancel()
	// stdin не закрывается: по EOF CLI может завершиться, не ответив.
	for _, message := range request {
		if _, err := fmt.Fprintln(stdin, message); err != nil {
			return err
		}
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		more, done, err := reply(scanner.Bytes())
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		for _, message := range more {
			if _, err := fmt.Fprintln(stdin, message); err != nil {
				return err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return errors.New(cmd.Path + " закрыл stdout без ответа")
}

// Request запускает cmd, пишет в его stdin сообщения request, по одному в строке, и возвращает первую строку stdout,
// для которой isResponse вернул true. Получив её, Request убивает группу процессов cmd.
//
// cmd.Env nil — окружение текущего процесса; cmd.Timeout ограничивает весь обмен, 0 — без предела. Ошибка — cmd не
// запустился, закрыл stdout без ответа или не ответил вовремя.
func Request(ctx context.Context, cmd agent.Command, request []string, isResponse func(line []byte) bool) ([]byte, error) {
	var answer []byte
	err := Dialog(ctx, cmd, request, func(line []byte) ([]string, bool, error) {
		if !isResponse(line) {
			return nil, false, nil
		}
		answer = append([]byte(nil), line...)
		return nil, true, nil
	})
	if err != nil {
		return nil, err
	}
	return answer, nil
}
