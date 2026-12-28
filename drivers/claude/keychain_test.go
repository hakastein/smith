package claude_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/hakastein/smith/drivers"
	"github.com/hakastein/smith/drivers/claude"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const userService = "Claude Code-credentials"

func fakeKeychain(t *testing.T) (bin, store string) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("Keychain есть только в macOS")
	}
	bin = t.TempDir()
	store = t.TempDir()
	writeScript(t, bin, "security", `store='`+store+`'
[ -f "$store/locked" ] && { echo 'User interaction is not allowed.' >&2; exit 36; }
if [ "$1" = "-i" ]; then
  read -r line
  svc=$(printf '%s' "$line" | sed -E 's/.* -s "([^"]*)".*/\1/')
  printf '%s' "$line" | sed -E 's/.* -X ([0-9a-f]*).*/\1/' | xxd -r -p > "$store/$svc"
  exit 0
fi
op=$1
shift
while [ $# -gt 0 ]; do
  [ "$1" = "-s" ] && svc=$2
  shift
done
[ -f "$store/$svc" ] || exit 44
case $op in
find-generic-password) cat "$store/$svc"; echo ;;
delete-generic-password) rm "$store/$svc" ;;
esac
`)
	return bin, store
}

func hashedService(dir string) string {
	sum := sha256.Sum256([]byte(dir))
	return userService + "-" + hex.EncodeToString(sum[:])[:8]
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

func TestGapsKeychain(t *testing.T) {
	bin := writeScript(t, t.TempDir(), "claude", "exit 0\n")

	t.Run("вход в Keychain", func(t *testing.T) {
		kcBin, store := fakeKeychain(t)
		require.NoError(t, os.WriteFile(filepath.Join(store, userService), []byte(`{"v":1}`), 0o600))
		env := map[string]string{"HOME": t.TempDir(), "PATH": kcBin + ":/usr/bin:/bin"}
		assert.Empty(t, claude.Gaps(context.Background(), drivers.Settings{Bin: bin}, env))
	})

	t.Run("вход в Keychain каталога профиля", func(t *testing.T) {
		kcBin, store := fakeKeychain(t)
		profDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(store, hashedService(profDir)), []byte(`{"v":1}`), 0o600))
		env := map[string]string{"HOME": t.TempDir(), "PATH": kcBin + ":/usr/bin:/bin"}
		gaps := claude.Gaps(context.Background(), drivers.Settings{Bin: bin, Env: [][2]string{{"CLAUDE_CONFIG_DIR", profDir}}}, env)
		assert.Empty(t, gaps)
	})

	t.Run("нет входа", func(t *testing.T) {
		kcBin, _ := fakeKeychain(t)
		env := map[string]string{"HOME": t.TempDir(), "PATH": kcBin + ":/usr/bin:/bin"}
		assert.Equal(t, []string{"auth-claude"}, gapIDs(claude.Gaps(context.Background(), drivers.Settings{Bin: bin}, env)))
	})

	t.Run("Keychain недоступен", func(t *testing.T) {
		kcBin, store := fakeKeychain(t)
		require.NoError(t, os.WriteFile(filepath.Join(store, "locked"), nil, 0o600))
		env := map[string]string{"HOME": t.TempDir(), "PATH": kcBin + ":/usr/bin:/bin"}
		assert.Equal(t, []string{"auth-claude"}, gapIDs(claude.Gaps(context.Background(), drivers.Settings{Bin: bin}, env)))
	})
}

func keychainSetup(t *testing.T, dir, kcBin string) drivers.Setup {
	return drivers.Setup{
		Env:      map[string]string{"HOME": t.TempDir(), "PATH": kcBin + ":/usr/bin:/bin"},
		EnvOrder: []string{"HOME", "PATH"},
		StageBin: dir,
		Tmp:      dir,
		Logger:   quiet,
	}
}

func TestKeychainLogin(t *testing.T) {
	t.Run("обновлённый вход возвращается в Keychain", func(t *testing.T) {
		kcBin, store := fakeKeychain(t)
		require.NoError(t, os.WriteFile(filepath.Join(store, userService), []byte(`{"v":1}`), 0o600))
		dir := t.TempDir()
		seen := filepath.Join(dir, "seen")
		bin := writeScript(t, dir, "claude", `cat "$CLAUDE_CONFIG_DIR/.credentials.json" > '`+seen+`'
svc="Claude Code-credentials-$(printf '%s' "$CLAUDE_CONFIG_DIR" | shasum -a 256 | cut -c1-8)"
printf '{"v":2}' > '`+store+`'/"$svc"
rm "$CLAUDE_CONFIG_DIR/.credentials.json"
`)
		d, err := claude.New(drivers.Settings{Bin: bin}, keychainSetup(t, dir, kcBin))
		require.NoError(t, err)
		runStage(t, d, "stage", dir)

		assert.Equal(t, `{"v":1}`, readFile(t, seen))
		assert.Equal(t, `{"v":2}`, readFile(t, filepath.Join(store, userService)))
		entries, err := os.ReadDir(store)
		require.NoError(t, err)
		assert.Len(t, entries, 1)
	})

	t.Run("вход из Keychain после обновления у пользователя", func(t *testing.T) {
		kcBin, store := fakeKeychain(t)
		require.NoError(t, os.WriteFile(filepath.Join(store, userService), []byte(`{"v":1}`), 0o600))
		dir := t.TempDir()
		seen := filepath.Join(dir, "seen")
		bin := writeScript(t, dir, "claude", `cat "$CLAUDE_CONFIG_DIR/.credentials.json" > '`+seen+`'`+"\n")
		d, err := claude.New(drivers.Settings{Bin: bin}, keychainSetup(t, dir, kcBin))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(store, userService), []byte(`{"v":"user"}`), 0o600))
		runStage(t, d, "stage", dir)

		assert.Equal(t, `{"v":"user"}`, readFile(t, seen))
		assert.Equal(t, `{"v":"user"}`, readFile(t, filepath.Join(store, userService)))
	})

	t.Run("переменная входа важнее Keychain", func(t *testing.T) {
		kcBin, store := fakeKeychain(t)
		require.NoError(t, os.WriteFile(filepath.Join(store, userService), []byte(`{"v":1}`), 0o600))
		dir := t.TempDir()
		envFile := filepath.Join(dir, "env")
		bin := writeScript(t, dir, "claude", "env -0 > '"+envFile+"'\n")
		d, err := claude.New(drivers.Settings{Bin: bin, Env: [][2]string{{"CLAUDE_CODE_OAUTH_TOKEN", "tok"}}}, keychainSetup(t, dir, kcBin))
		require.NoError(t, err)
		runStage(t, d, "stage", dir)

		got := readEnv(t, envFile)
		assert.Equal(t, "tok", got["CLAUDE_CODE_OAUTH_TOKEN"])
		assert.NoFileExists(t, filepath.Join(got["CLAUDE_CONFIG_DIR"], ".credentials.json"))
	})

	t.Run("Keychain недоступен", func(t *testing.T) {
		kcBin, store := fakeKeychain(t)
		require.NoError(t, os.WriteFile(filepath.Join(store, "locked"), nil, 0o600))
		dir := t.TempDir()
		_, err := claude.New(drivers.Settings{Bin: writeScript(t, dir, "claude", "exit 0\n")}, keychainSetup(t, dir, kcBin))
		require.Error(t, err)
	})
}

func TestFileLoginRefresh(t *testing.T) {
	t.Run("обновлённый вход возвращается в файл пользователя", func(t *testing.T) {
		dir := t.TempDir()
		home := t.TempDir()
		userFile := filepath.Join(home, ".claude", ".credentials.json")
		require.NoError(t, os.MkdirAll(filepath.Dir(userFile), 0o755))
		require.NoError(t, os.WriteFile(userFile, []byte(`{"v":1}`), 0o600))
		bin := writeScript(t, dir, "claude", `printf '{"v":2}' > "$CLAUDE_CONFIG_DIR/.credentials.json"`+"\n")
		d, err := claude.New(drivers.Settings{Bin: bin}, drivers.Setup{
			Env: map[string]string{"HOME": home, "PATH": "/usr/bin:/bin"}, EnvOrder: []string{"HOME", "PATH"},
			StageBin: dir, Tmp: dir, Logger: quiet,
		})
		require.NoError(t, err)
		runStage(t, d, "stage", dir)

		assert.Equal(t, `{"v":2}`, readFile(t, userFile))
	})

	t.Run("новый вход пользователя не перезаписывается", func(t *testing.T) {
		dir := t.TempDir()
		home := t.TempDir()
		userFile := filepath.Join(home, ".claude", ".credentials.json")
		require.NoError(t, os.MkdirAll(filepath.Dir(userFile), 0o755))
		require.NoError(t, os.WriteFile(userFile, []byte(`{"v":1}`), 0o600))
		bin := writeScript(t, dir, "claude", `printf '{"v":2}' > "$CLAUDE_CONFIG_DIR/.credentials.json"
printf '{"v":"user"}' > "$HOME/.claude/.credentials.json"
`)
		d, err := claude.New(drivers.Settings{Bin: bin}, drivers.Setup{
			Env: map[string]string{"HOME": home, "PATH": "/usr/bin:/bin"}, EnvOrder: []string{"HOME", "PATH"},
			StageBin: dir, Tmp: dir, Logger: quiet,
		})
		require.NoError(t, err)
		runStage(t, d, "stage", dir)

		assert.Equal(t, `{"v":"user"}`, readFile(t, userFile))
	})
}
