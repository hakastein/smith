package drivers

import (
	"slices"

	"github.com/hakastein/smith/prices"
)

// Settings — программа драйвера и её окружение: настройки сервиса, общие для всех запусков драйвера.
type Settings struct {
	Bin  string
	Args []string
	Env  [][2]string // переменные сверх белого списка, по порядку
	// Readable — каталоги, открытые строгой песочнице всегда: сам драйвер и его рантайм.
	Readable []string
	// Prices — цены моделей; модели без цены дают запуск с неизвестной ценой.
	Prices prices.Catalog
}

// setsLogin — задаёт ли Settings.Env хоть одну переменную входа из login.
func (s Settings) setsLogin(login []string) bool {
	for _, kv := range s.Env {
		if slices.Contains(login, kv[0]) {
			return true
		}
	}
	return false
}

// Over — окружение экземпляра драйвера: env с Settings.Env поверх. login — переменные входа драйвера (каталог
// конфигурации и авторизация): задаёт Settings.Env хоть одну из них — из env не берётся ни одна.
func (s Settings) Over(env map[string]string, login []string) map[string]string {
	dropLogin := s.setsLogin(login)
	out := make(map[string]string, len(env)+len(s.Env))
	for k, v := range env {
		if dropLogin && slices.Contains(login, k) {
			continue
		}
		out[k] = v
	}
	for _, kv := range s.Env {
		out[kv[0]] = kv[1]
	}
	return out
}
