package codex

import (
	"context"

	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/drivers/codex/internal/appserver"
	"github.com/hakastein/smith/internal/launch"
)

// CheckModels спрашивает у codex из settings с окружением env (nil — окружение процесса), примет ли он каждую модель и
// усилие из models под текущим входом. Ответы возвращаются в порядке models.
//
// Все модели проверяются за один запуск app-server с пределом в минуту. CheckModels не тратит токенов. Из settings
// берутся только Bin и Args. Скрытые модели каталога принимаются, но в Offered не попадают.
//
// Ошибка — codex не запустился, не ответил за минуту, ответил ошибкой, в нём нет входа или настроен собственный
// провайдер. Вход только по CODEX_API_KEY из окружения — тоже ошибка, хотя запуск с ним работает: app-server не видит
// этого ключа. При ошибке ответов нет ни по одной модели.
func CheckModels(ctx context.Context, settings drivers.Settings, env []string, models []drivers.Model) ([]drivers.ModelCheck, error) {
	dialog := appserver.NewModelDialog(models)
	if err := launch.Dialog(ctx, appServer(settings, env), dialog.Requests(), dialog.Reply); err != nil {
		return nil, err
	}
	return dialog.Checks(), nil
}
