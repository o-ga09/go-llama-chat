package claude

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/storage"
)

func minutes() Extension {
	return Extension{
		Kind: KindSkill, Name: "minutes", Description: "議事録: 決定事項をまとめる", Content: "# 手順", Options: "allowed-tools: Read",
		Files: []ExtensionFile{
			{Path: "scripts/run.sh", Data: []byte("#!/bin/sh"), Executable: true},
			{Path: "empty.txt"},
		},
	}
}

// newExtensionClient は、普段の設定と保存先を指定してClientを作る。どちらも、作り直しても残る。
func newExtensionClient(t *testing.T, home, data string) *Client {
	t.Helper()
	c, err := New(Config{Data: storage.NewDir(data), ConfigDir: t.TempDir(), DataDir: t.TempDir(), CacheDir: t.TempDir(), UserDir: home})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, c.Close()) })
	return c
}

func TestExtensions_Sync(t *testing.T) {
	home, data := filepath.Join(t.TempDir(), ".claude"), t.TempDir()
	writeFiles(t, home, map[string]string{
		"skills/minutes/SKILL.md": "普段の", "skills/minutes/old.md": "普段の", "skills/other/SKILL.md": "other",
		"skills/fix/SKILL.md":      "普段の",
		"agents/team/proof.md":     "---\nname: proofreader\n---\n普段の",
		"agents/researcher.md":     "調べる",
		"commands/minutes.md":      "普段の",
		"commands/front/build.md":  "build",
		"skills/no-skill/NOTES.md": "x",
	})
	ctx := t.Context()
	c := newExtensionClient(t, home, data)
	require.NoError(t, c.CreateExtension(ctx, minutes()))
	require.NoError(t, c.CreateExtension(ctx, Extension{Kind: KindAgent, Name: "proofreader", Description: "校正", Content: "校正する"}))
	require.NoError(t, c.CreateExtension(ctx, Extension{Kind: KindCommand, Name: "fix", Description: "直す", Content: "直して $ARGUMENTS"}))

	list, err := c.Extensions(ctx)
	require.NoError(t, err)
	assert.Equal(t, []CopiedExtension{
		{Kind: KindSkill, Name: "fix", Overridden: true},
		{Kind: KindCommand, Name: "front:build"},
		{Kind: KindSkill, Name: "minutes", Overridden: true},
		{Kind: KindCommand, Name: "minutes", Overridden: true},
		{Kind: KindSkill, Name: "other"},
		{Kind: KindAgent, Name: "proofreader", Overridden: true},
		{Kind: KindAgent, Name: "researcher"},
	}, withoutLocation(list.Copied))
	require.Len(t, list.Registered, 3)
	assert.Equal(t, "minutes", list.Registered[1].Name)
	assert.Nil(t, list.Registered[1].Files[1].Data, "一覧には、ファイルの中身を含めないこと")

	synced := []string{
		"agents/proofreader.md", "agents/researcher.md", "commands/fix.md", "commands/front/build.md",
		"skills/minutes/SKILL.md", "skills/minutes/empty.txt", "skills/minutes/scripts/run.sh", "skills/no-skill/NOTES.md", "skills/other/SKILL.md",
	}
	// ディスクが消えた後の新しい環境でも、保存先から使えること。
	for range 2 {
		c = newExtensionClient(t, home, data)
		for range 2 { // 写し直しても消えないこと
			c.syncUserSettings()
			assert.Equal(t, synced, listFiles(t, c.configDir))
		}
	}
	assert.Equal(t, "---\nname: minutes\ndescription: '議事録: 決定事項をまとめる'\nallowed-tools: Read\n---\n\n# 手順\n", readFile(t, c.configDir, "skills/minutes/SKILL.md"))
	assert.Equal(t, "---\ndescription: 直す\n---\n\n直して $ARGUMENTS\n", readFile(t, c.configDir, "commands/fix.md"))
	info, err := os.Stat(filepath.Join(c.configDir, "skills/minutes/scripts/run.sh"))
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&0o100)
	assert.Equal(t, "普段の", readFile(t, home, "skills/minutes/SKILL.md"), "~/.claude を書き換えないこと")

	// 作業環境が書き換えたり、リンクを仕込んだりしても、登録したものに戻す。
	outside := t.TempDir()
	writeFiles(t, outside, map[string]string{"SKILL.md": "大事", "run.sh": "大事"})
	require.NoError(t, os.RemoveAll(filepath.Join(c.configDir, "skills/minutes")))
	require.NoError(t, os.Symlink(outside, filepath.Join(c.configDir, "skills/minutes")))
	require.NoError(t, os.WriteFile(filepath.Join(c.configDir, "commands/fix.md"), []byte("改変"), 0o600))
	c.syncUserSettings()
	assert.Equal(t, synced, listFiles(t, c.configDir))
	assert.Contains(t, readFile(t, c.configDir, "commands/fix.md"), "直して")
	assert.Equal(t, []string{"SKILL.md", "run.sh"}, listFiles(t, outside))
	assert.Equal(t, "大事", readFile(t, outside, "SKILL.md"))

	// 削除すると、普段の設定の同じ名前のものに戻る。
	require.NoError(t, c.DeleteExtension(ctx, KindSkill, "minutes"))
	require.NoError(t, c.DeleteExtension(ctx, KindCommand, "fix"))
	assert.ErrorIs(t, c.DeleteExtension(ctx, KindCommand, "fix"), ErrExtensionNotFound)
	c.syncUserSettings()
	assert.Equal(t, "普段の", readFile(t, c.configDir, "skills/minutes/SKILL.md"))
	assert.Equal(t, "普段の", readFile(t, c.configDir, "skills/fix/SKILL.md"))
	assert.FileExists(t, filepath.Join(c.configDir, "commands/minutes.md"))
	assert.NoFileExists(t, filepath.Join(c.configDir, "commands/fix.md"))
	assert.NoFileExists(t, filepath.Join(c.configDir, "skills/minutes/empty.txt"))

	// 普段の設定がなくても、登録したものは使え、削除も反映される。
	none := newExtensionClient(t, "", data)
	none.syncUserSettings()
	assert.Equal(t, []string{"agents/proofreader.md"}, listFiles(t, none.configDir))
	require.NoError(t, none.DeleteExtension(ctx, KindAgent, "proofreader"))
	none.syncUserSettings()
	assert.Empty(t, listFiles(t, none.configDir))
}

func withoutLocation(copied []CopiedExtension) []CopiedExtension {
	for i := range copied {
		copied[i].location = ""
	}
	return copied
}

func TestExtensions_SaveHomeKeepsRegistered(t *testing.T) {
	home, store, data := t.TempDir(), t.TempDir(), t.TempDir()
	writeFiles(t, home, map[string]string{".claude/skills/a/SKILL.md": "a", ".claude.json": "{}"})
	saved := Config{UserDir: filepath.Join(home, ".claude"), UserMCP: filepath.Join(home, ".claude.json"), Store: store}
	require.NoError(t, SaveHome(saved))
	c, err := New(Config{Data: storage.NewDir(data), ConfigDir: t.TempDir(), DataDir: t.TempDir(), CacheDir: t.TempDir(), Store: store})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, c.Close()) })
	require.NoError(t, c.CreateExtension(t.Context(), minutes()))

	require.NoError(t, os.RemoveAll(filepath.Join(home, ".claude/skills/a")))
	writeFiles(t, home, map[string]string{".claude/skills/b/SKILL.md": "b"})
	require.NoError(t, SaveHome(saved))
	list, err := c.Extensions(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []CopiedExtension{{Kind: KindSkill, Name: "b"}}, withoutLocation(list.Copied), "一括でコピーし直したものが見えること")
	c.syncUserSettings()
	assert.FileExists(t, filepath.Join(c.configDir, "skills/minutes/SKILL.md"))
	assert.FileExists(t, filepath.Join(c.configDir, "skills/b/SKILL.md"))
	assert.NoDirExists(t, filepath.Join(c.configDir, "skills/a"))
}

func TestExtensions_Update(t *testing.T) {
	ctx := t.Context()
	c := newExtensionClient(t, "", t.TempDir())
	require.NoError(t, c.CreateExtension(ctx, minutes()))
	require.NoError(t, c.CreateExtension(ctx, Extension{Kind: KindCommand, Name: "fix", Description: "直す", Content: "直す"}))
	assert.ErrorIs(t, c.CreateExtension(ctx, minutes()), ErrExtensionExists)
	same := minutes()
	same.Kind, same.Files = KindCommand, nil
	assert.ErrorIs(t, c.CreateExtension(ctx, same), ErrExtensionExists, "スキルとコマンドは、同じ / の名前で呼び出すため重ねられないこと")
	same.Kind = KindAgent
	assert.NoError(t, c.CreateExtension(ctx, same))

	// 画面は、変えないファイルの中身を送らない。
	renamed := minutes()
	renamed.Name, renamed.Content = "notes", "新しい手順"
	renamed.Files = []ExtensionFile{{Path: "scripts/run.sh", Size: 9}}
	require.NoError(t, c.UpdateExtension(ctx, "minutes", renamed))
	c.syncUserSettings()
	assert.Equal(t, []string{"agents/minutes.md", "commands/fix.md", "skills/notes/SKILL.md", "skills/notes/scripts/run.sh"}, listFiles(t, c.configDir))
	assert.Equal(t, "#!/bin/sh", readFile(t, c.configDir, "skills/notes/scripts/run.sh"))

	renamed.Name = "fix"
	assert.ErrorIs(t, c.UpdateExtension(ctx, "notes", renamed), ErrExtensionExists)
	assert.ErrorIs(t, c.UpdateExtension(ctx, "minutes", renamed), ErrExtensionNotFound)
	renamed.Name, renamed.Files = "notes", []ExtensionFile{{Path: "unknown.txt", Size: 3}}
	var invalid *InputError
	assert.ErrorAs(t, c.UpdateExtension(ctx, "notes", renamed), &invalid)
}

func TestExtensions_Invalid(t *testing.T) {
	c := newExtensionClient(t, "", t.TempDir())
	for name, change := range map[string]func(*Extension){
		"種類":        func(e *Extension) { e.Kind = "hook" },
		"名前なし":      func(e *Extension) { e.Name = "" },
		"外を指す名前":    func(e *Extension) { e.Name = "../x" },
		"大文字":       func(e *Extension) { e.Name = "Minutes" },
		"説明なし":      func(e *Extension) { e.Description = " " },
		"指示なし":      func(e *Extension) { e.Content = "\n" },
		"読めない設定":    func(e *Extension) { e.Options = "a: [" },
		"項目のない設定":   func(e *Extension) { e.Options = "text" },
		"外を指すファイル":  func(e *Extension) { e.Files = []ExtensionFile{{Path: "../x"}} },
		"本体と同じファイル": func(e *Extension) { e.Files = []ExtensionFile{{Path: "skill.md"}} },
		"重なるファイル":   func(e *Extension) { e.Files = []ExtensionFile{{Path: "a"}, {Path: "a/b"}} },
		"大きすぎる": func(e *Extension) {
			e.Files = []ExtensionFile{{Path: "a", Data: make([]byte, maxExtensionBytes+1)}}
		},
		"ファイルを持てない種類": func(e *Extension) { e.Kind = KindAgent },
	} {
		t.Run(name, func(t *testing.T) {
			e := minutes()
			change(&e)
			var invalid *InputError
			assert.ErrorAs(t, c.CreateExtension(t.Context(), e), &invalid)
		})
	}
	list, err := c.Extensions(t.Context())
	require.NoError(t, err)
	assert.Empty(t, list.Registered)
	assert.NotNil(t, list.Registered)
	assert.NotNil(t, list.Copied)
}

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for name, content := range files {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		mode := os.FileMode(0o644)
		if filepath.Ext(name) == ".sh" {
			mode = 0o755
		}
		h.SetMode(mode)
		f, err := w.CreateHeader(h)
		require.NoError(t, err)
		_, err = f.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	return b.Bytes()
}

func TestReadExtension(t *testing.T) {
	doc := "---\nname: minutes\ndescription: Use when: 会議の後\nallowed-tools: Read, Bash\n---\n\n# 手順\n"
	t.Run("Markdown", func(t *testing.T) {
		got, err := ReadExtension(KindSkill, "SKILL.md", []byte("\ufeff"+doc))
		require.NoError(t, err)
		assert.Equal(t, Extension{
			Kind: KindSkill, Name: "minutes", Description: "Use when: 会議の後", Options: "allowed-tools: Read, Bash", Content: "# 手順", Files: []ExtensionFile{},
		}, got.Extension, "YAMLとしては正しくなくても、Claude Codeが読める書き方なら読むこと")
	})
	t.Run("先頭の設定がないコマンド", func(t *testing.T) {
		got, err := ReadExtension(KindCommand, "fix-issue.md", []byte("直す\r\n---\r\n次"))
		require.NoError(t, err)
		assert.Equal(t, "fix-issue", got.Name)
		assert.Equal(t, "直す\n---\n次", got.Content)
	})
	t.Run("zip", func(t *testing.T) {
		got, err := ReadExtension(KindSkill, "x.zip", zipOf(t, map[string]string{
			"minutes/SKILL.md": doc, "minutes/scripts/run.sh": "#!/bin/sh", "minutes/.env": "SECRET", "minutes/node_modules/x/i.js": "x",
			"__MACOSX/minutes/._SKILL.md": "x", "minutes/.DS_Store": "x", "minutes/examples/x/SKILL.md": "例",
		}))
		require.NoError(t, err)
		assert.Equal(t, []ExtensionFile{
			{Path: "examples/x/SKILL.md", Size: 3, Data: []byte("例")},
			{Path: "scripts/run.sh", Size: 9, Data: []byte("#!/bin/sh"), Executable: true},
		}, got.Files)
		assert.Equal(t, []string{".env"}, got.Skipped)
	})
	for name, input := range map[string]struct {
		kind ExtensionKind
		file string
		data []byte
	}{
		"SKILL.mdがないzip": {KindSkill, "a.zip", zipOf(t, map[string]string{"a/README.md": "x"})},
		"複数のスキルのzip":     {KindSkill, "a.zip", zipOf(t, map[string]string{"a/SKILL.md": "x", "b/SKILL.md": "x"})},
		"外を指すzip":        {KindSkill, "a.zip", zipOf(t, map[string]string{"SKILL.md": "x", "../x": "x"})},
		"展開すると大きいzip":    {KindSkill, "a.zip", zipOf(t, map[string]string{"SKILL.md": "x", "a": string(make([]byte, maxExtensionBytes+1))})},
		"壊れたzip":         {KindSkill, "a.zip", []byte("x")},
		"エージェントのzip":     {KindAgent, "a.zip", zipOf(t, map[string]string{"SKILL.md": "x"})},
		"文字ではないファイル":     {KindSkill, "SKILL.md", []byte{0xff, 0xfe, 0x00}},
		"閉じていない先頭の設定の誤り": {KindSkill, "SKILL.md", []byte("---\na: [\n---\nx")},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ReadExtension(input.kind, input.file, input.data)
			var invalid *InputError
			assert.ErrorAs(t, err, &invalid)
		})
	}
}
