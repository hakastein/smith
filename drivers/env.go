package drivers

import (
	"slices"
	"strings"

	"github.com/hakastein/smith/broker"
)

// Окружение запуска — белый список: токены сервиса и всё прочее, чего здесь нет, в процесс модели не попадает.
// Нужное сверх этого драйверу задаёт Settings.Env.
var baseEnv = []string{"PATH", "HOME", "LANG", "TZ", "TMPDIR", "USER", "SHELL", "TERM",
	// сеть и доверие: без них драйвер за прокси не достучится до своего API
	"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy", "ALL_PROXY", "all_proxy",
	"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "SSL_CERT_DIR"}

// Environ — окружение запуска: базовые переменные, переменные входа драйвера login,
// каталог команд агента первым в PATH и переменные из настроек драйвера поверх окружения прогона.
func (s Setup) Environ(settings Settings, login []string) []string {
	dropLogin := settings.setsLogin(login)
	last := make(map[string]int, len(settings.Env))
	for i, kv := range settings.Env {
		last[kv[0]] = i
	}
	var out []string
	for _, name := range s.EnvOrder {
		if name == "PATH" {
			continue
		}
		if _, ok := last[name]; ok {
			continue
		}
		if dropLogin && slices.Contains(login, name) {
			continue
		}
		if slices.Contains(baseEnv, name) || strings.HasPrefix(name, "LC_") || slices.Contains(login, name) {
			out = append(out, name+"="+s.Env[name])
		}
	}
	path := s.Env["PATH"]
	if i, ok := last["PATH"]; ok {
		path = settings.Env[i][1]
	}
	out = append(out, "PATH="+s.StageBin+":"+path)
	for i, kv := range settings.Env {
		if kv[0] == "PATH" || last[kv[0]] != i {
			continue
		}
		out = append(out, kv[0]+"="+kv[1])
	}
	return out
}

// StageEnv — переменные запуска сверх окружения драйвера: Env и путь к сокету команд агента.
func (a Args) StageEnv() []string {
	if a.Socket == "" {
		return a.Env
	}
	return append(slices.Clone(a.Env), broker.SocketEnv+"="+a.Socket)
}
