package claude

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/storage"
)

// newClientOn は、保存先を共有し、ほかは何も残っていない別のマシンで起動したClientを作る。
func newClientOn(t *testing.T, store string) *Client {
	t.Helper()
	dir := t.TempDir()
	c, err := New(Config{
		Data: storage.NewDir(filepath.Join(dir, "vault")), ConfigDir: filepath.Join(dir, "config"), DataDir: filepath.Join(dir, "data"), CacheDir: filepath.Join(dir, "cache"),
		UserDir: filepath.Join(dir, ".claude"), UserMCP: filepath.Join(dir, ".claude.json"), Store: store,
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, c.Close()) })
	return c
}

func readFile(t *testing.T, elem ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(elem...))
	require.NoError(t, err)
	return string(data)
}

func TestSavedLogin(t *testing.T) {
	store := filepath.Join(t.TempDir(), "claude")
	first := newClientOn(t, store)
	assert.Equal(t, Account{}, first.Account())
	assert.Empty(t, listFiles(t, store), "ログインしていなければ、何も保存しないこと")

	writeFiles(t, first.configDir, map[string]string{
		credentialsFile: claudeLogin,
		accountFile:     `{"oauthAccount":{"emailAddress":"me@example.com"},"projects":{"/work":{}},"numStartups":3}`,
	})
	first.saveLogin()
	assert.NotContains(t, readFile(t, store, savedLoginName), "projects", "ログインに関係のないものは保存しないこと")

	second := newClientOn(t, store)
	want := Account{LoggedIn: true, Email: "me@example.com", Plan: "max"}
	assert.Equal(t, want, second.Account())
	assert.JSONEq(t, claudeLogin, readFile(t, second.configDir, credentialsFile))

	// 作業中に、Claude Codeがトークンを更新した。
	writeFiles(t, second.configDir, map[string]string{credentialsFile: strings.ReplaceAll(claudeLogin, `"refresh"`, `"refresh-2"`)})
	second.saveLogin()
	assert.Contains(t, readFile(t, store, savedLoginName), "refresh-2")

	// 先に起動していたほうも、次に使うときに新しいほうを使う。
	writeFiles(t, first.configDir, map[string]string{accountFile: `{"oauthAccount":{"emailAddress":"me@example.com"},"numStartups":4}`})
	first.loadLogin()
	assert.Contains(t, readFile(t, first.configDir, credentialsFile), "refresh-2")
	assert.Contains(t, readFile(t, first.configDir, accountFile), `"numStartups":4`, "ほかの項目を消さないこと")

	// 書き込みの途中のものは保存しない。
	writeFiles(t, second.configDir, map[string]string{credentialsFile: `{"claudeAiOauth":{"acc`})
	second.saveLogin()
	assert.Contains(t, readFile(t, store, savedLoginName), "refresh-2")
	writeFiles(t, store, map[string]string{savedLoginName: `{"credentials":{}}`})
	second.loadLogin()
	assert.Contains(t, readFile(t, second.configDir, credentialsFile), `"acc`, "保存していない変更を上書きしないこと")

	require.NoError(t, os.Remove(filepath.Join(second.configDir, credentialsFile)))
	writeFiles(t, second.configDir, map[string]string{accountFile: `{}`})
	second.saveLogin()
	assert.NoFileExists(t, filepath.Join(store, savedLoginName), "ログアウトしたら、保存したものも消すこと")
	first.loadLogin()
	assert.Equal(t, Account{}, first.Account())
	assert.Equal(t, Account{}, newClientOn(t, store).Account())
}

func TestSavedLogin_DoesNotFollowLinks(t *testing.T) {
	// 作業環境のプログラムは、設定の置き場所に、ホストのファイルを指すリンクを作れる。
	const secret = `{"mcpServers":{"x":{"env":{"TOKEN":"host-secret"}}},"oauthAccount":{"emailAddress":"host-secret"}}`
	host, store := t.TempDir(), t.TempDir()
	writeFiles(t, host, map[string]string{"secret.json": secret})
	c := newClientOn(t, store)
	for _, name := range []string{credentialsFile, accountFile} {
		require.NoError(t, errors.Join(os.RemoveAll(filepath.Join(c.configDir, name)), os.Symlink(filepath.Join(host, "secret.json"), filepath.Join(c.configDir, name))))
	}

	c.saveLogin()
	assert.Empty(t, listFiles(t, store))
	assert.NotContains(t, c.Account().Email, "host-secret")
	require.NoError(t, writeLogin(c.configDir, []byte(`{"credentials":`+claudeLogin+`}`)))

	assert.JSONEq(t, claudeLogin, readFile(t, c.configDir, credentialsFile))
	assert.JSONEq(t, `{}`, readFile(t, c.configDir, accountFile), "リンクの先の中身を写さないこと")
	assert.JSONEq(t, secret, readFile(t, host, "secret.json"), "リンクの先に書き込まないこと")
}

func TestSavedLogin_KeepsRefreshedTokens(t *testing.T) {
	saveInterval = 10 * time.Millisecond
	t.Cleanup(func() { saveInterval = 10 * time.Second })
	store := t.TempDir()
	c := newClientOn(t, store)
	writeFiles(t, c.configDir, map[string]string{credentialsFile: claudeLogin})
	assert.Eventually(t, func() bool {
		_, err := os.Stat(filepath.Join(store, savedLoginName))
		return err == nil
	}, 5*time.Second, 10*time.Millisecond, "作業が途中で止まっても残るように、終わるのを待たずに保存すること")
}

func TestLogin_WithoutStore(t *testing.T) {
	c := newTestClient(t, "exit 1")
	writeFiles(t, c.configDir, map[string]string{credentialsFile: claudeLogin})
	c.saveLogin()
	c.loadLogin()
	assert.True(t, c.Account().LoggedIn)
}

// archived は、保存した設定に含まれるファイルを返す。
func archived(t *testing.T, store string) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(strings.NewReader(readFile(t, store, savedHomeName)))
	require.NoError(t, err)
	files := map[string]string{}
	for r := tar.NewReader(gz); ; {
		header, err := r.Next()
		if err == io.EOF {
			return files
		}
		require.NoError(t, err)
		if header.Typeflag == tar.TypeReg {
			content, err := io.ReadAll(r)
			require.NoError(t, err)
			files[header.Name] = string(content)
		}
	}
}

func TestSaveHome(t *testing.T) {
	home, dotfiles, store := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "claude")
	cfg := Config{UserDir: filepath.Join(home, ".claude"), UserMCP: filepath.Join(home, ".claude.json"), Store: store}
	require.ErrorContains(t, SaveHome(cfg), ".claude", "設定が見つからないときに、空のものを保存しないこと")
	assert.NoFileExists(t, filepath.Join(store, savedHomeName))

	writeFiles(t, home, map[string]string{
		".claude/CLAUDE.md": "指示", ".claude/skills/a/SKILL.md": "a", ".claude/skills/a/.env": "x", ".claude/skills/a/id_ed25519": "x", ".claude/skills/a/x.p12": "x",
		".claude/agents/b.md": "b", ".claude/.credentials.json": "x", ".claude/history.jsonl": "x", ".claude/projects/p/s.jsonl": "x",
		".claude/settings.json": `{"model":"opus","hooks":{"Stop":[]},"env":{"TOKEN":"x"},"permissions":{"defaultMode":"auto","deny":["Read(.env)"]}}`,
		".claude.json": `{"oauthAccount":{"emailAddress":"me@example.com"},"projects":{"/Users/me/app":{}},"mcpServers":{
			"open":{"type":"http","url":"https://mcp.example.com/mcp"},
			"token":{"type":"http","url":"https://a.example.com","headers":{"Authorization":"Bearer secret"}},
			"query":{"type":"http","url":"https://b.example.com/?key=secret"},
			"user":{"type":"http","url":"https://me:secret@c.example.com/"},
			"env":{"type":"http","url":"https://${HOST_WITH_SECRET}/"},
			"local":{"command":"npx","args":["x"],"env":{"TOKEN":"secret"}}}}`,
	})
	writeFiles(t, dotfiles, map[string]string{"linked/SKILL.md": "linked", "linked/run.sh": "#!/bin/sh"})
	require.NoError(t, os.Chmod(filepath.Join(dotfiles, "linked/run.sh"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(dotfiles, "linked"), filepath.Join(home, ".claude/skills/linked")))

	require.NoError(t, SaveHome(cfg))

	files := archived(t, store)
	assert.JSONEq(t, `{"disableAllHooks":true,"model":"opus","permissions":{"defaultMode":"auto","deny":["Read(.env)"]}}`, files[".claude/settings.json"])
	assert.JSONEq(t, `{"mcpServers":{"open":{"type":"http","url":"https://mcp.example.com/mcp"}}}`, files[".claude.json"])
	delete(files, ".claude/settings.json")
	delete(files, ".claude.json")
	assert.Equal(t, map[string]string{
		".claude/CLAUDE.md": "指示", ".claude/skills/a/SKILL.md": "a", ".claude/agents/b.md": "b",
		".claude/skills/linked/SKILL.md": "linked", ".claude/skills/linked/run.sh": "#!/bin/sh",
	}, files)

	// クラウドの作業環境が使う。
	c := newClientOn(t, store)
	settings, err := c.Settings.Get()
	require.NoError(t, err)
	assert.Equal(t, ModeAuto, settings.Mode, "確認の仕方も、普段の設定に従うこと")
	c.syncUserSettings()
	assert.Equal(t, "指示", readFile(t, c.configDir, "CLAUDE.md"))
	info, err := os.Stat(filepath.Join(c.configDir, "skills/linked/run.sh"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode())
	assert.Equal(t, map[string]mcpServer{"open": {URL: "https://mcp.example.com/mcp"}}, readMCPServers(c.mcpConfig))

	// 手元で変えたものと消したものが、起動したままの環境にも反映される。
	require.NoError(t, os.RemoveAll(filepath.Join(home, ".claude/skills/a")))
	require.NoError(t, os.Remove(filepath.Join(home, ".claude/settings.json")))
	writeFiles(t, home, map[string]string{".claude/CLAUDE.md": "新しい指示", ".claude.json": `{}`})
	require.NoError(t, SaveHome(cfg))
	c.syncUserSettings()
	assert.Equal(t, "新しい指示", readFile(t, c.configDir, "CLAUDE.md"))
	assert.NoDirExists(t, filepath.Join(c.configDir, "skills/a"))
	assert.FileExists(t, filepath.Join(c.configDir, "skills/linked/SKILL.md"))
	assert.NoFileExists(t, filepath.Join(c.configDir, "settings.json"))
	assert.Empty(t, readMCPServers(c.mcpConfig))

	// 壊れたものを受け取っても、前のものを使い続ける。
	writeFiles(t, store, map[string]string{savedHomeName: "broken"})
	c.syncUserSettings()
	assert.Equal(t, "新しい指示", readFile(t, c.configDir, "CLAUDE.md"))
}

func TestLogin_WithCode(t *testing.T) {
	// Claude Code 2.1.358 の動きに合わせている。途中までのコードなら待ち続け、間違っていれば終わる。
	script := `
case "$1 $2" in
"auth login")
  "$BROWSER" "https://claude.com/cai/oauth/authorize?redirect_uri=http%3A%2F%2Flocalhost%3A1234%2Fcallback"
  echo "Opening browser to sign in…"
  printf "If the browser didn't open, visit:\nhttps://claude.ai/oauth/authorize?z-abc\nPaste code here if prompted > "
  read -r code
  [ "$code" = "good#state" ] || { echo "Couldn't log in: $code" >&2; exit 1; }
  echo '` + claudeLogin + `' > "$CLAUDE_CONFIG_DIR/.credentials.json" ;;
"auth logout") rm "$CLAUDE_CONFIG_DIR/.credentials.json" ;;
esac`
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	c := newTestClient(t, script)
	c.remoteLogin, c.saved.dir = true, t.TempDir()

	require.ErrorIs(t, c.SubmitLoginCode(t.Context(), "good#state"), ErrNotLoggingIn)
	page, err := c.Login(t.Context(), LoginClaude)
	require.NoError(t, err)
	assert.Equal(t, "https://claude.ai/oauth/authorize?z-abc", page, "localhostに戻らないURLを返すこと")
	assert.Equal(t, Account{Pending: true, NeedsCode: true}, c.Account())
	for _, code := range []string{"", "good", "good#", "#state", "good#state\nx", "a b#c"} {
		require.ErrorIs(t, c.SubmitLoginCode(t.Context(), code), ErrInvalidLoginCode, "%q", code)
	}
	assert.True(t, c.Account().Pending, "貼り直せること")

	err = c.SubmitLoginCode(t.Context(), "wrong#state")
	require.ErrorIs(t, err, ErrLoginRejected)
	assert.NotContains(t, err.Error()+logs.String(), "wrong#state", "コードをログに残さないこと")
	assert.Equal(t, Account{}, c.Account())

	_, err = c.Login(t.Context(), LoginClaude)
	require.NoError(t, err)
	require.NoError(t, c.SubmitLoginCode(t.Context(), " good#state\n"))
	assert.Equal(t, Account{LoggedIn: true, Plan: "max"}, c.Account())
	var saved struct {
		Credentials json.RawMessage `json:"credentials"`
	}
	require.NoError(t, json.Unmarshal([]byte(readFile(t, c.saved.dir, savedLoginName)), &saved))
	assert.JSONEq(t, claudeLogin, string(saved.Credentials), "完了を伝える前に保存しておくこと")
	assert.NotContains(t, logs.String(), "good#state")

	require.NoError(t, c.Logout(t.Context()))
	assert.NoFileExists(t, filepath.Join(c.saved.dir, savedLoginName))
}

func TestLoginPage(t *testing.T) {
	tests := []struct {
		name, output, want string
	}{
		{"正常系: 案内の中から探す", "visit:\nhttps://claude.ai/oauth/authorize?z-a\n", "https://claude.ai/oauth/authorize?z-a"},
		{"正常系: まだ途中", "visit:\nhttps://claude.ai/oauth/auth", ""},
		{"正常系: URLがない", "Opening browser to sign in…\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			w := &pageFinder{found: func(page string) { got = page }}
			for _, b := range []byte(tt.output) { // どこで区切れて届いてもよい
				_, err := w.Write([]byte{b})
				require.NoError(t, err)
			}
			assert.Equal(t, tt.want, got)
		})
	}
}
