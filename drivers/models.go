package drivers

// Model — модель и усилие, о которых CheckModels пакета драйвера спрашивает CLI. Name и Effort пишутся так же, как
// Args.Model и Args.Effort. Пустой Effort — усилие по умолчанию.
type Model struct{ Name, Effort string }

// Refusal — что именно CLI не принял: модель или усилие.
type Refusal string

const (
	// RefusedModel — под текущим входом у CLI нет такой модели.
	RefusedModel Refusal = "model"
	// RefusedEffort — модель есть, но CLI не называет усилия среди её усилий.
	RefusedEffort Refusal = "effort"
)

// ModelCheck — ответ CLI о модели. Пустой Refused — модель принята.
type ModelCheck struct {
	Refused Refusal
	// Offered — что CLI предлагает взамен: модели при RefusedModel, усилия этой модели при RefusedEffort. Пустой
	// Offered при RefusedEffort значит, что усилий у модели нет совсем.
	Offered []string
}
