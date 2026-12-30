package claude

import (
	"context"

	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/drivers/claude/internal/control"
	"github.com/hakastein/smith/internal/launch"
)

// CheckModels спрашивает у Claude Code из settings с окружением env (nil — окружение процесса), примет ли он каждую
// модель и усилие из models под текущим входом. Ответы возвращаются в порядке models.
//
// Все модели проверяются за один запуск CLI с пределом в минуту. CheckModels не тратит токенов, не сохраняет сессию и
// не запускает хуков. Из settings берутся только Bin и Args. Усилие проверяется, только если CLI называет усилия этой
// модели; иначе проверяется одно имя. Псевдоним вроде opus CLI принимает и с отозванным входом.
//
// Ошибка — CLI не запустился, не ответил за минуту, в нём нет входа или он не проверил хотя бы одну модель: отказал с
// кодом, отличным от not_found. При ошибке ответов нет ни по одной модели.
func CheckModels(ctx context.Context, settings drivers.Settings, env []string, models []drivers.Model) ([]drivers.ModelCheck, error) {
	dialog := control.NewModelDialog(models)
	if err := launch.Dialog(ctx, control.Command(settings, env), dialog.Requests(), dialog.Reply); err != nil {
		return nil, err
	}
	return dialog.Checks(), nil
}
