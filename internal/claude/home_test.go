package claude

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeFiles は、パスと中身の組からファイルを作る。
func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
}

func listFiles(t *testing.T, dir string) []string {
	t.Helper()
	files := []string{}
	require.NoError(t, fs.WalkDir(os.DirFS(dir), ".", func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, name)
		}
		return err
	}))
	return files
}

func TestSyncHome(t *testing.T) {
	home, target, dotfiles := filepath.Join(t.TempDir(), ".claude"), t.TempDir(), t.TempDir()
	settings, err := json.Marshal(map[string]any{
		"model": "opus", "hooks": map[string]any{"Stop": []any{}}, "statusLine": map[string]any{"command": "x"},
		"env": map[string]any{"TOKEN": "secret"}, "enabledPlugins": map[string]any{"p@m": true, "off@m": false},
		"permissions": map[string]any{"defaultMode": "auto", "deny": []string{"Read(.env)"}, "additionalDirectories": []string{"/Users/me"}},
	})
	require.NoError(t, err)
	plugin := home + "/plugins/cache/m/p/1"
	installed, err := json.Marshal(map[string]any{"plugins": map[string]any{
		"p@m": []any{map[string]any{"installPath": plugin}}, "off@m": []any{map[string]any{"installPath": home + "/plugins/cache/m/off/1"}},
	}})
	require.NoError(t, err)
	writeFiles(t, home, map[string]string{
		"settings.json": string(settings), "history.jsonl": "x", ".credentials.json": "x", "projects/a/b.jsonl": "x",
		"skills/local/SKILL.md": "local", "skills/local/node_modules/x/index.js": "x", "skills/local/.env": "x", "skills/local/id.pem": "x",
		"plugins/marketplaces/m/.claude-plugin/marketplace.json": "{}", "plugins/marketplaces/m/plugins/big/README.md": "x",
		"plugins/installed_plugins.json":  string(installed),
		"plugins/cache/m/p/1/.mcp.json":   `{"mcpServers":{"a":{"type":"http","url":"https://mcp.example.com/x"},"b":{"command":"x"}}}`,
		"plugins/cache/m/off/1/.mcp.json": `{"c":{"type":"http","url":"https://off.example.com"}}`,
	})
	writeFiles(t, dotfiles, map[string]string{"CLAUDE.md": "指示", "skills/linked/SKILL.md": "linked", "skills/linked/run.sh": "x"})
	require.NoError(t, os.Chmod(filepath.Join(dotfiles, "skills/linked/run.sh"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(dotfiles, "CLAUDE.md"), filepath.Join(home, "CLAUDE.md")))
	require.NoError(t, os.Symlink(filepath.Join(dotfiles, "skills/linked"), filepath.Join(home, "skills/linked")))
	require.NoError(t, os.Symlink(home, filepath.Join(home, "skills/loop")))
	writeFiles(t, target, map[string]string{".credentials.json": "login", "projects/keep.jsonl": "x", "skills/removed/SKILL.md": "old"})

	require.NoError(t, syncHome(home, target, false, nil))

	assert.Subset(t, listFiles(t, target), []string{
		".credentials.json", "projects/keep.jsonl", // 作業環境のログインと会話には触れない
		"CLAUDE.md", "skills/linked/SKILL.md", "skills/local/SKILL.md", "settings.json", "plugins/marketplaces/m/.claude-plugin/marketplace.json",
	})
	for _, name := range []string{"history.jsonl", "projects/a/b.jsonl", "skills/removed/SKILL.md", "skills/local/node_modules/x/index.js", "skills/local/.env", "skills/local/id.pem", "plugins/marketplaces/m/plugins/big/README.md"} {
		assert.NoFileExists(t, filepath.Join(target, name))
	}
	login, err := os.ReadFile(filepath.Join(target, ".credentials.json"))
	require.NoError(t, err)
	assert.Equal(t, "login", string(login))
	info, err := os.Lstat(filepath.Join(target, "skills/linked/run.sh"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode(), "リンクではなく中身を、実行権限ごと写すこと")

	got, err := os.ReadFile(filepath.Join(target, "settings.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"disableAllHooks":true,"model":"opus","enabledPlugins":{"p@m":true,"off@m":false},"permissions":{"deny":["Read(.env)"]}}`, string(got))
	list, err := os.ReadFile(filepath.Join(target, "plugins/installed_plugins.json"))
	require.NoError(t, err)
	assert.Contains(t, string(list), `"/claude-config/plugins/cache/m/p/1"`)
	assert.Equal(t, []string{"mcp.example.com"}, pluginHosts(target))

	// 変えたものと消したものだけが反映される。
	require.NoError(t, os.RemoveAll(filepath.Join(home, "skills/local")))
	writeFiles(t, dotfiles, map[string]string{"skills/linked/SKILL.md": "updated"})
	require.NoError(t, syncHome(home, target, false, nil))
	assert.NoDirExists(t, filepath.Join(target, "skills/local"))
	updated, err := os.ReadFile(filepath.Join(target, "skills/linked/SKILL.md"))
	require.NoError(t, err)
	assert.Equal(t, "updated", string(updated))

	require.NoError(t, syncHome(filepath.Join(home, "none"), target, false, nil), "普段の設定がなくても動くこと")
}

func TestDownloadTools(t *testing.T) {
	var packed bytes.Buffer
	gz := gzip.NewWriter(&packed)
	_, err := gz.Write(tarOf(t, [2]string{"x-1/bin/hello", "#!/bin/sh\necho hello $1\n"}, [2]string{"x-1/README", "x"}))
	require.NoError(t, errors.Join(err, gz.Close()))
	raw := []byte("#!/bin/sh\necho raw\n")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/x.tgz" {
			_, _ = w.Write(packed.Bytes())
			return
		}
		_, _ = w.Write(raw)
	}))
	t.Cleanup(srv.Close)
	hash := func(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
	set := []tool{
		{name: "x", version: "1", strip: "x-1/", url: srv.URL + "/x.tgz", sha256: hash(packed.Bytes()), commands: map[string]string{"hello": "bin/hello"}},
		{name: "raw", version: "2", url: srv.URL + "/raw-arm64", sha256: hash(raw), commands: map[string]string{"raw": "raw"}},
	}
	bad := set[0]
	bad.sha256 = hash([]byte("other"))
	dir := t.TempDir()
	report := func(int64, int64) {}

	require.ErrorContains(t, downloadTools(t.Context(), dir, []tool{bad}, report), "sha256")
	assert.Empty(t, listFiles(t, dir), "改変された配布物を残さないこと")
	require.NoError(t, downloadTools(t.Context(), dir, set, report))
	assert.Equal(t, []string{"raw-2/raw", "x-1/README", "x-1/bin/hello"}, listFiles(t, dir))
	srv.Close()
	require.NoError(t, downloadTools(t.Context(), dir, set, report), "あるものは取り直さないこと")
	assert.NotEqual(t, toolsID(set), toolsID(set[:1]))

	// VMの中で、名前だけで呼べること。
	c := newTestClient(t, readLine+initLine+`
hello world > out.txt; raw >> out.txt; echo cached > /cache/x
touch /opt/tools/x 2>/dev/null && echo writable >> out.txt
`+resultLine)
	c.env.tools = set
	require.NoError(t, downloadTools(t.Context(), c.env.toolsDir(), nil, report))
	require.NoError(t, os.RemoveAll(c.env.toolsDir()))
	require.NoError(t, os.Rename(dir, c.env.toolsDir()))
	_, err = c.Run(t.Context(), manualTask("x"), func(Event) {})
	require.NoError(t, err)
	out, err := os.ReadFile(filepath.Join(c.Workspaces.root, sessionID, "out.txt"))
	require.NoError(t, err)
	assert.Equal(t, "hello world\nraw\n", string(out))
	assert.FileExists(t, filepath.Join(c.env.dir, "guest-cache", "x"))
}
