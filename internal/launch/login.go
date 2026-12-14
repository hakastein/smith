package launch

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/hakastein/smith/drivers"
)

// Login — как драйвер входит в CLI: каталог входа, файл входа в нём, переменные авторизации.
type Login struct {
	DirVar  string   // переменная каталога входа; пусто — каталог только от HOME
	HomeDir string   // каталог по умолчанию внутри HOME
	File    string   // файл входа внутри каталога
	Vars    []string // переменные авторизации
	Hint    string   // команда входа для сообщения пробела
}

// Names — переменные окружения входа драйвера: переменная каталога и переменные авторизации.
func (l Login) Names() []string {
	if l.DirVar == "" {
		return slices.Clone(l.Vars)
	}
	names := make([]string, 0, 1+len(l.Vars))
	names = append(names, l.DirVar)
	return append(names, l.Vars...)
}

// Dir — каталог входа: переменная DirVar из env или HomeDir внутри HOME.
func (l Login) Dir(env map[string]string) string {
	if l.DirVar != "" {
		if d := env[l.DirVar]; d != "" {
			return d
		}
	}
	return filepath.Join(HomeDir(env), l.HomeDir)
}

// Path — файл входа внутри Dir.
func (l Login) Path(env map[string]string) string {
	return filepath.Join(l.Dir(env), l.File)
}

// Gap — пробел входа драйвера, если в env не задана ни одна переменная из Vars и нет файла Path.
func (l Login) Gap(driver string, env map[string]string) []drivers.Gap {
	for _, name := range l.Vars {
		if env[name] != "" {
			return nil
		}
	}
	path := l.Path(env)
	if Exists(path) {
		return nil
	}
	msg := "драйверу " + driver + " нечем авторизоваться: нет " + path
	if len(l.Vars) > 0 {
		msg += " и не задана ни одна из " + strings.Join(l.Vars, ", ")
	}
	if l.Hint != "" {
		msg += " — " + l.Hint
	}
	return []drivers.Gap{{ID: "auth-" + driver, Message: msg}}
}
