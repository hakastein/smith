package drivers

// Model — модель и усилие, о которых спрашивают CLI. Пустой Effort — усилие по умолчанию.
type Model struct{ Name, Effort string }

// Refusal — что именно CLI не принимает.
type Refusal string

const (
	RefusedModel  Refusal = "model"
	RefusedEffort Refusal = "effort"
)

// ModelCheck — ответ CLI о модели. Пустой Refused — модель принята.
type ModelCheck struct {
	Refused Refusal
	// Offered — что CLI предлагает взамен: модели или усилия этой модели. Пуст, когда усилий у модели нет совсем.
	Offered []string
}
