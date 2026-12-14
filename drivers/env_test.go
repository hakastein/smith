package drivers_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/hakastein/smith/drivers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOver(t *testing.T) {
	login := []string{"LOGIN_DIR", "LOGIN_KEY", "LOGIN_TOKEN"}
	base := map[string]string{
		"HOME":       "/base",
		"LOGIN_DIR":  "/base/dir",
		"LOGIN_KEY":  "base-key",
		"HTTP_PROXY": "http://a.example.com",
	}
	snapshot := maps.Clone(base)

	tests := []struct {
		name string
		env  [][2]string
		want map[string]string
	}{
		{
			name: "без входа",
			env:  [][2]string{{"HTTP_PROXY", "http://b.example.com"}, {"EXTRA", "1"}},
			want: map[string]string{
				"HOME":       "/base",
				"LOGIN_DIR":  "/base/dir",
				"LOGIN_KEY":  "base-key",
				"HTTP_PROXY": "http://b.example.com",
				"EXTRA":      "1",
			},
		},
		{
			name: "с переменной входа",
			env:  [][2]string{{"LOGIN_TOKEN", "prof-tok"}, {"HOME", "/prof"}},
			want: map[string]string{
				"HOME":        "/prof",
				"LOGIN_TOKEN": "prof-tok",
				"HTTP_PROXY":  "http://a.example.com",
			},
		},
		{
			name: "повтор имени",
			env:  [][2]string{{"LOGIN_DIR", "/first"}, {"LOGIN_DIR", "/second"}},
			want: map[string]string{
				"HOME":       "/base",
				"LOGIN_DIR":  "/second",
				"HTTP_PROXY": "http://a.example.com",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := (drivers.Settings{Env: tc.env}).Over(base, login)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, snapshot, base)
		})
	}
}

func TestEnviron(t *testing.T) {
	login := []string{"LOGIN_DIR", "LOGIN_KEY", "LOGIN_TOKEN"}
	base := map[string]string{
		"HOME":      "/base",
		"PATH":      "/usr/bin",
		"LOGIN_DIR": "/base/dir",
		"LOGIN_KEY": "base-key",
		"SECRET":    "drop",
	}
	snapshot := maps.Clone(base)
	setup := drivers.Setup{
		Env:      base,
		EnvOrder: []string{"HOME", "PATH", "LOGIN_DIR", "LOGIN_KEY", "SECRET"},
		StageBin: "/stage",
	}

	tests := []struct {
		name string
		env  [][2]string
		want map[string]string
	}{
		{
			name: "без входа",
			want: map[string]string{
				"HOME":      "/base",
				"PATH":      "/stage:/usr/bin",
				"LOGIN_DIR": "/base/dir",
				"LOGIN_KEY": "base-key",
			},
		},
		{
			name: "с переменной входа",
			env:  [][2]string{{"LOGIN_TOKEN", "prof-tok"}},
			want: map[string]string{
				"HOME":        "/base",
				"PATH":        "/stage:/usr/bin",
				"LOGIN_TOKEN": "prof-tok",
			},
		},
		{
			name: "перекрытие без дубликатов",
			env:  [][2]string{{"HOME", "/prof"}, {"PATH", "/prof/bin"}, {"X", "1"}, {"X", "2"}},
			want: map[string]string{
				"HOME":      "/prof",
				"PATH":      "/stage:/prof/bin",
				"LOGIN_DIR": "/base/dir",
				"LOGIN_KEY": "base-key",
				"X":         "2",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			slice := setup.Environ(drivers.Settings{Env: tc.env}, login)
			got := make(map[string]string, len(slice))
			for _, entry := range slice {
				k, v, ok := strings.Cut(entry, "=")
				require.True(t, ok)
				_, dup := got[k]
				assert.False(t, dup, "дубликат переменной %s", k)
				got[k] = v
			}
			assert.Equal(t, tc.want, got)
			assert.Equal(t, snapshot, setup.Env)
		})
	}
}
