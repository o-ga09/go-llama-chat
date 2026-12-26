package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := hostGit(t.Context(), dir, []string{
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
	}, args...)
	require.NoError(t, err)
	return strings.TrimSpace(out)
}

func commit(t *testing.T, dir, name, content string) string {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "--quiet", "-m", name)
	return git(t, dir, "rev-parse", "HEAD")
}

func newRepo(t *testing.T, dir string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o700))
	git(t, dir, "init", "--quiet", "--initial-branch=main")
	return commit(t, dir, "a.txt", "1")
}

// useProjects は、普段のClaude Codeで使ったことのあるフォルダーを設定する。
func useProjects(t *testing.T, c *Client, paths ...string) {
	t.Helper()
	projects := map[string]any{}
	for _, p := range paths {
		projects[p] = map[string]any{}
	}
	data, err := json.Marshal(map[string]any{"projects": projects})
	require.NoError(t, err)
	c.mcpConfig = filepath.Join(t.TempDir(), ".claude.json")
	require.NoError(t, os.WriteFile(c.mcpConfig, data, 0o600))
}

func TestRepository_LocalCopyAndImport(t *testing.T) {
	c := newTestClient(t, "")
	local := filepath.Join(t.TempDir(), "app")
	first := newRepo(t, local)
	git(t, local, "remote", "add", "origin", "git@github.com:me/app.git")
	git(t, local, "update-ref", "refs/remotes/origin/main", first)
	require.NoError(t, os.WriteFile(filepath.Join(local, ".env"), []byte("SECRET=1"), 0o600))
	worktree := filepath.Join(t.TempDir(), "wt")
	git(t, local, "worktree", "add", "--quiet", "--detach", worktree)
	useProjects(t, c, local, worktree, filepath.Join(t.TempDir(), "gone"), t.TempDir())
	assert.Equal(t, []LocalRepository{{Path: local, Name: "app"}}, c.Repositories())

	r := session.CodeRepository{Path: local}
	require.NoError(t, c.checkout(t.Context(), sessionID, r))
	copied := filepath.Join(c.Workspaces.root, sessionID, "app")
	assert.Equal(t, first, git(t, copied, "rev-parse", "HEAD"))
	assert.Equal(t, "main", git(t, copied, "rev-parse", "--abbrev-ref", "HEAD"))
	assert.Equal(t, first, git(t, copied, "rev-parse", "origin/main"), "リモートの状態も引き継ぐこと")
	assert.Equal(t, "git@github.com:me/app.git", git(t, copied, "remote", "get-url", "origin"))
	assert.NoFileExists(t, filepath.Join(copied, ".env"), "管理していないファイルを写さないこと")
	assert.DirExists(t, filepath.Join(copied, ".git"), "元のリポジトリを指さない、独立した複製であること")
	_, err := os.Stat(filepath.Join(copied, ".git", "objects", "info", "alternates"))
	assert.ErrorIs(t, err, os.ErrNotExist)

	files, err := c.Workspaces.changes(sessionID, snapshot{})
	require.NoError(t, err)
	assert.Empty(t, files, "リポジトリの中のファイルを、作ったファイルとして並べないこと")

	// VMの中での作業と、受け渡し用のファイルを作るところを再現する。
	git(t, copied, "switch", "--quiet", "-c", "feature/x")
	second := commit(t, copied, "b.txt", "2")
	require.NoError(t, c.checkout(t.Context(), sessionID, r), "作業中の複製を作り直さないこと")
	assert.Equal(t, second, git(t, copied, "rev-parse", "HEAD"))
	git(t, copied, "bundle", "create", "--quiet", "../"+bundleFile, "--branches", "--not", baseRef)

	branches, err := c.ImportBranches(t.Context(), sessionID, r)
	require.NoError(t, err)
	assert.Equal(t, []string{"claude/feature/x"}, branches)
	assert.Equal(t, second, git(t, local, "rev-parse", "claude/feature/x"))
	assert.Equal(t, first, git(t, local, "rev-parse", "HEAD"), "今のブランチを変えないこと")

	for _, bad := range []session.CodeRepository{{}, {Path: "/etc"}, {Path: worktree}, {GitHub: "../x"}, {GitHub: "a/b/c"}, {GitHub: "-x/y"}, {Path: local, GitHub: "a/b"}} {
		assert.ErrorIs(t, c.checkout(t.Context(), sessionID, bad), ErrRepository, "%+v", bad)
	}
}

func TestRepository_GitHubMirrorAndStore(t *testing.T) {
	remotes := t.TempDir()
	remote := filepath.Join(remotes, "me", "app")
	first := newRepo(t, remote)
	store := t.TempDir()
	open := func() *Client {
		c := newTestClient(t, "")
		c.githubURL, c.repoStore = remotes+"/", store
		return c
	}
	c := open()
	r := session.CodeRepository{GitHub: "me/app"}
	require.NoError(t, c.checkout(t.Context(), sessionID, r))
	assert.Equal(t, first, git(t, filepath.Join(c.Workspaces.root, sessionID, "app"), "rev-parse", "HEAD"))
	bundle := filepath.Join(store, "me", "app.bundle")
	saved, err := os.Stat(bundle)
	require.NoError(t, err)

	// 変わっていなければ、保存し直さない。
	_, err = c.mirror(t.Context(), "me/app")
	require.NoError(t, err)
	again, err := os.Stat(bundle)
	require.NoError(t, err)
	assert.Equal(t, saved.ModTime(), again.ModTime())

	// ディスクが残らない環境で起動し直しても、保存した分は取得し直さず、差分だけを取りに行く。
	second := commit(t, remote, "b.txt", "2")
	fresh := open()
	path, err := fresh.mirror(t.Context(), "me/app")
	require.NoError(t, err)
	assert.Equal(t, second, git(t, path, "rev-parse", "main"))
	heads := git(t, path, "bundle", "list-heads", bundle)
	assert.Contains(t, heads, second, "増えた分も保存すること")

	require.NoError(t, os.Rename(remote, remote+"-gone"))
	last := open()
	_, err = last.mirror(t.Context(), "me/app")
	require.Error(t, err, "取得できなければ、古いまま進めないこと")
	assert.DirExists(t, filepath.Join(last.env.dir, "repos", "me", "app.git"), "保存したファイルから復元していること")
}
