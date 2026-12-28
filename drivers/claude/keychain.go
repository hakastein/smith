package claude

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/hakastein/smith/agent"
	"github.com/hakastein/smith/internal/launch"
)

// keychainService — запись Keychain, в которой Claude Code в macOS хранит вход каталога конфигурации по умолчанию.
const keychainService = "Claude Code-credentials"

// stdinLimit — длина строки, которую `security -i` принимает из stdin; секрет длиннее уходит аргументом.
const stdinLimit = 4000

// errNoItem — записи нет: `security` отвечает кодом 44.
var errNoItem = errors.New("в Keychain нет входа Claude Code")

// keychain — записи входа Claude Code в Keychain пользователя account; читаются и пишутся через `security`.
type keychain struct {
	bin     string
	account string
}

// newKeychain — Keychain окружения env: `security` из его PATH, пользователь из USER. nil — не macOS.
func newKeychain(env map[string]string) *keychain {
	if runtime.GOOS != "darwin" {
		return nil
	}
	bin := "/usr/bin/security"
	for _, dir := range filepath.SplitList(env["PATH"]) {
		if p := filepath.Join(dir, "security"); launch.Exists(p) {
			bin = p
			break
		}
	}
	account := env["USER"]
	if account == "" {
		if u, err := user.Current(); err == nil {
			account = u.Username
		}
	}
	return &keychain{bin: bin, account: account}
}

// serviceFor — запись входа каталога конфигурации configDir: Claude Code привязывает её к CLAUDE_CONFIG_DIR
// первыми восемью знаками sha256 пути. Пустой configDir — каталог по умолчанию.
func serviceFor(configDir string) string {
	if configDir == "" {
		return keychainService
	}
	sum := sha256.Sum256([]byte(configDir))
	return keychainService + "-" + hex.EncodeToString(sum[:])[:8]
}

func (k *keychain) run(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, k.bin, args...)
	agent.Group(cmd)
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 44 {
		return nil, errNoItem
	}
	if err != nil {
		return nil, fmt.Errorf("Keychain недоступен: %s (%w)", strings.TrimSpace(stderr.String()), err)
	}
	return out, nil
}

func (k *keychain) read(ctx context.Context, service string) ([]byte, error) {
	out, err := k.run(ctx, "", "find-generic-password", "-a", k.account, "-s", service, "-w")
	return bytes.TrimSuffix(out, []byte("\n")), err
}

// write сохраняет вход в запись service. Секрет идёт через stdin `security -i`, чтобы не попасть в список
// процессов; сохранённое сверяется чтением.
func (k *keychain) write(ctx context.Context, service string, data []byte) error {
	secret := hex.EncodeToString(data)
	line := "add-generic-password -U -a " + quote(k.account) + " -s " + quote(service) + " -X " + secret + "\n"
	var err error
	if len(line) <= stdinLimit {
		_, err = k.run(ctx, line, "-i")
	} else {
		_, err = k.run(ctx, "", "add-generic-password", "-U", "-a", k.account, "-s", service, "-X", secret)
	}
	if err != nil {
		return err
	}
	got, err := k.read(ctx, service)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, data) {
		return errors.New("Keychain не сохранил вход Claude Code")
	}
	return nil
}

func (k *keychain) remove(ctx context.Context, service string) error {
	_, err := k.run(ctx, "", "delete-generic-password", "-a", k.account, "-s", service)
	if errors.Is(err, errNoItem) {
		return nil
	}
	return err
}

func quote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

// mirror — копия входа пользователя в личном каталоге конфигурации private. Перед запуском она берёт свежий вход
// пользователя из file или, если file пуст, из Keychain; после запуска обновлённый токен возвращается туда же:
// обновление выдаёт новый токен обновления, и прежний у пользователя перестаёт действовать. Вход, который
// пользователь сменил сам, не перезаписывается. seen — вход, с которым копия совпадала в последний раз.
type mirror struct {
	mu      sync.Mutex
	file    string
	kc      *keychain
	private string
	seen    []byte
}

func (m *mirror) privateFile() string { return filepath.Join(m.private, login.File) }

func (m *mirror) source(ctx context.Context) ([]byte, error) {
	if m.file != "" {
		return os.ReadFile(m.file)
	}
	return m.kc.read(ctx, serviceFor(""))
}

func (m *mirror) setSource(ctx context.Context, data []byte) error {
	if m.file != "" {
		return os.WriteFile(m.file, data, 0o600)
	}
	return m.kc.write(ctx, serviceFor(""), data)
}

func (m *mirror) pull(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, err := m.source(ctx)
	if errors.Is(err, errNoItem) {
		return nil
	}
	if err != nil {
		return err
	}
	if bytes.Equal(data, m.seen) {
		return nil
	}
	if err := os.WriteFile(m.privateFile(), data, 0o600); err != nil {
		return err
	}
	if m.kc != nil {
		if err := m.kc.remove(ctx, serviceFor(m.private)); err != nil {
			return err
		}
	}
	m.seen = data
	return nil
}

// push возвращает пользователю вход, обновлённый в личном каталоге. Обновлённый токен Claude Code в macOS пишет в
// запись Keychain личного каталога, а файл удаляет: вход переносится обратно в файл, запись удаляется.
func (m *mirror) push(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var current []byte
	inKeychain := false
	if m.kc != nil {
		data, err := m.kc.read(ctx, serviceFor(m.private))
		switch {
		case err == nil:
			current, inKeychain = data, true
		case !errors.Is(err, errNoItem):
			return err
		}
	}
	if !inKeychain {
		data, err := os.ReadFile(m.privateFile())
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		current = data
	}
	if !bytes.Equal(current, m.seen) {
		src, err := m.source(ctx)
		if err != nil && !errors.Is(err, errNoItem) && !os.IsNotExist(err) {
			return err
		}
		if err == nil && bytes.Equal(src, m.seen) {
			if err := m.setSource(ctx, current); err != nil {
				return err
			}
		}
	}
	if inKeychain {
		if err := os.WriteFile(m.privateFile(), current, 0o600); err != nil {
			return err
		}
		if err := m.kc.remove(ctx, serviceFor(m.private)); err != nil {
			return err
		}
	}
	m.seen = current
	return nil
}
