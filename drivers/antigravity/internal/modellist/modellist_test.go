package modellist_test

import (
	"os"
	"testing"

	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/drivers/antigravity/internal/modellist"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheck(t *testing.T) {
	list, err := os.ReadFile("testdata/models.txt")
	require.NoError(t, err)
	unknown := drivers.ModelCheck{Refused: drivers.RefusedModel,
		Offered: []string{"gemini-4-neon", "gemini-4-carbon", "gemini-pro-orchestrator-neon", "gemini-pro-orchestrator"}}
	cases := []struct {
		name  string
		model drivers.Model
		want  drivers.ModelCheck
	}{
		{"полный ID", drivers.Model{Name: "gemini-4-neon-high"}, drivers.ModelCheck{}},
		{"полный ID и то же усилие", drivers.Model{Name: "gemini-4-neon-high", Effort: "high"}, drivers.ModelCheck{}},
		{"полный ID и другое усилие", drivers.Model{Name: "gemini-4-neon-high", Effort: "low"},
			drivers.ModelCheck{Refused: drivers.RefusedEffort, Offered: []string{"high"}}},
		{"модель без усилия", drivers.Model{Name: "gemini-4-neon"}, drivers.ModelCheck{}},
		{"модель и усилие", drivers.Model{Name: "gemini-4-neon", Effort: "xhigh"}, drivers.ModelCheck{}},
		{"неподдерживаемое усилие", drivers.Model{Name: "gemini-4-neon", Effort: "max"},
			drivers.ModelCheck{Refused: drivers.RefusedEffort, Offered: []string{"low", "medium", "high", "xhigh"}}},
		{"усилие другой модели", drivers.Model{Name: "gemini-4-carbon", Effort: "xhigh"},
			drivers.ModelCheck{Refused: drivers.RefusedEffort, Offered: []string{"low", "medium", "high"}}},
		{"у модели нет усилий", drivers.Model{Name: "gemini-pro-orchestrator"}, drivers.ModelCheck{}},
		{"усилие для модели без усилий", drivers.Model{Name: "gemini-pro-orchestrator", Effort: "high"},
			drivers.ModelCheck{Refused: drivers.RefusedEffort}},
		{"неизвестная модель", drivers.Model{Name: "neon"}, unknown},
		{"полный ID с усилием, которого у модели нет", drivers.Model{Name: "gemini-4-carbon-xhigh"}, unknown},
	}
	var models []drivers.Model
	for _, c := range cases {
		models = append(models, c.model)
	}
	got, err := modellist.Check(string(list), models)
	require.NoError(t, err)
	require.Len(t, got, len(cases))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) { assert.Equal(t, c.want, got[i]) })
	}
}

func TestCheckWithoutIDs(t *testing.T) {
	got, err := modellist.Check("No models available\n", []drivers.Model{{Name: "gemini-4-neon"}})
	assert.Error(t, err)
	assert.Nil(t, got)
}
