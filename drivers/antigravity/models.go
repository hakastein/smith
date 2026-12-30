package antigravity

import (
	"context"

	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/drivers/antigravity/internal/modellist"
)

// CheckModels спрашивает у agy из settings с окружением env (nil — окружение процесса), примет ли он каждую модель и
// усилие из models под текущим входом. Ответы возвращаются в порядке models.
//
// Все модели проверяются за один запуск `agy models` с пределом в минуту. CheckModels не тратит токенов. Из settings
// берутся только Bin и Args. Усилие задаётся отдельно (gemini-4-neon и high) или в полном ID (gemini-4-neon-high); к
// полному ID подходит только его собственное усилие. При RefusedModel в Offered — имена без усилий.
//
// Ошибка — agy не запустился, не ответил за минуту, вышел с ненулевым кодом (так он отвечает без входа) или не назвал
// ни одной модели. При ошибке ответов нет ни по одной модели.
func CheckModels(ctx context.Context, settings drivers.Settings, env []string, models []drivers.Model) ([]drivers.ModelCheck, error) {
	data, err := query(ctx, settings, env, "models")
	if err != nil {
		return nil, err
	}
	return modellist.Check(string(data), models)
}
