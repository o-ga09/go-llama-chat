package claude

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 作業環境のプログラムは、設定の置き場所に、手元のファイルを指すリンクを作れる。
func TestSyncHome_PlantedLinks(t *testing.T) {
	files := map[string]string{
		"CLAUDE.md": "指示", "settings.json": `{"model":"opus"}`, "skills/a/SKILL.md": "a", "agents/b.md": "b",
		"plugins/cache/m/p/1/x.md":                               "x",
		"plugins/installed_plugins.json":                         `{"plugins":{}}`,
		"plugins/known_marketplaces.json":                        `{}`,
		"plugins/marketplaces/m/.claude-plugin/marketplace.json": `{}`,
	}
	for _, link := range []string{
		"plugins", "plugins/cache", "plugins/cache/m", "plugins/marketplaces", "plugins/marketplaces/m",
		"plugins/installed_plugins.json", "skills", "skills/a", "skills/a/SKILL.md", "agents", "commands",
		"CLAUDE.md", "settings.json",
	} {
		t.Run(link, func(t *testing.T) {
			home, target, outside := filepath.Join(t.TempDir(), ".claude"), t.TempDir(), t.TempDir()
			writeFiles(t, home, files)
			precious := map[string]string{
				"data/x": "大事", "cache/x": "大事", "store/x": "大事", "synced/x": "大事", "SKILL.md": "大事",
				"m/x": "大事", "a/SKILL.md": "大事", "b.md": "大事", "1/x.md": "大事", "installed_plugins.json": "大事", ".claude-plugin/x": "大事",
			}
			writeFiles(t, outside, precious)
			to := outside
			if filepath.Ext(link) != "" {
				to = filepath.Join(outside, "SKILL.md")
			}
			require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(target, link)), 0o700))
			require.NoError(t, os.Symlink(to, filepath.Join(target, link)))

			require.NoError(t, syncHome(home, target, false, nil))

			assert.Len(t, listFiles(t, outside), len(precious), "外にファイルを作ったり消したりしないこと")
			for name, content := range precious {
				assert.Equal(t, content, readFile(t, outside, name))
			}
			for name := range files {
				assert.FileExists(t, filepath.Join(target, name))
			}
			for path := filepath.Join(target, link); path != target; path = filepath.Dir(path) {
				if info, err := os.Lstat(path); err == nil {
					assert.Zero(t, info.Mode()&os.ModeSymlink, "リンクを残さないこと: %s", path)
				}
			}
		})
	}
}

// 置き場所の中を指すリンクでも、会話やログイン情報を消さない。
func TestSyncHome_LinksInside(t *testing.T) {
	home, target := filepath.Join(t.TempDir(), ".claude"), t.TempDir()
	writeFiles(t, home, map[string]string{"skills/a/SKILL.md": "a", "settings.json": "{}"})
	writeFiles(t, target, map[string]string{"projects/x.jsonl": "会話", credentialsFile: "login"})
	require.NoError(t, os.Symlink("projects", filepath.Join(target, "skills")))
	require.NoError(t, os.Symlink(credentialsFile, filepath.Join(target, "settings.json")))

	require.NoError(t, syncHome(home, target, false, nil))

	assert.Equal(t, "会話", readFile(t, target, "projects/x.jsonl"))
	assert.Equal(t, "login", readFile(t, target, credentialsFile))
	assert.Equal(t, "a", readFile(t, target, "skills/a/SKILL.md"))
}
