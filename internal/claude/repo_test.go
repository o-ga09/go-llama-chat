package claude

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// inGuest は、VMの中で動かすスクリプトを、パスだけ置き換えてホストで動かす。
// go-linuxに含まれる最小のLinuxには、gitがないため。
func inGuest(t *testing.T, s shared, script string, args ...string) string {
	t.Helper()
	paths := strings.NewReplacer(guestRepoDir+"/", s.sharedDir()+"/", guestInboxDir+"/", s.inboxDir()+"/")
	for i := range args {
		args[i] = paths.Replace(args[i])
	}
	cmd := exec.CommandContext(t.Context(), "sh", append([]string{"-c", paths.Replace(script), "sh"}, args...)...)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	return string(out)
}

// openTree は、会話を始めるときの受け渡しを行い、作業フォルダーのパスを返す。
func openTree(t *testing.T, c *Client, r session.CodeRepository, tree string) (s shared, dir string) {
	t.Helper()
	source, mirror, err := c.repositorySource(t.Context(), r, nil)
	require.NoError(t, err)
	s = c.repos.open(r)
	state, err := s.prepare(t.Context(), source, mirror, tree, nil)
	require.NoError(t, err)
	inGuest(t, s, attachScript, s.tree(tree), tree)
	require.NoError(t, s.saveState(state))
	return s, filepath.Join(s.sharedDir(), treesDir, tree, s.name)
}

func dirNames(t *testing.T, dir string) (names []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func size(t *testing.T, s shared, name string) int64 {
	t.Helper()
	info, err := os.Stat(filepath.Join(s.inboxDir(), name))
	require.NoError(t, err)
	return info.Size()
}

func TestRepository_IsSharedBetweenConversations(t *testing.T) {
	c := newTestClient(t, "")
	local := filepath.Join(t.TempDir(), "app")
	first := newRepo(t, local)
	git(t, local, "remote", "add", "origin", "git@github.com:me/app.git")
	git(t, local, "update-ref", "refs/remotes/origin/main", first)
	git(t, local, "branch", "old")
	require.NoError(t, os.WriteFile(filepath.Join(local, ".env"), []byte("SECRET=1"), 0o600))
	worktree := filepath.Join(t.TempDir(), "wt")
	git(t, local, "worktree", "add", "--quiet", "--detach", worktree)
	useProjects(t, c, local, worktree, filepath.Join(t.TempDir(), "gone"), t.TempDir())
	assert.Equal(t, []LocalRepository{{Path: local, Name: "app"}}, c.Repositories())
	r := session.CodeRepository{Path: local}

	// 1つ目の会話
	s, one := openTree(t, c, r, "one")
	assert.Equal(t, first, git(t, one, "rev-parse", "HEAD"))
	assert.Equal(t, first, git(t, one, "rev-parse", "origin/main"))
	assert.Equal(t, first, git(t, one, "rev-parse", "local/old"))
	assert.Equal(t, "git@github.com:me/app.git", git(t, one, "remote", "get-url", "origin"))
	assert.Empty(t, git(t, one, "status", "--porcelain"), "展開した直後は、変更がないこと")
	assert.Equal(t, []string{"app"}, dirNames(t, filepath.Dir(one)), "途中のファイルを残さないこと")
	assert.NoFileExists(t, filepath.Join(one, ".env"), "管理していないファイルを写さないこと")
	assert.NoFileExists(t, filepath.Join(s.sharedDir(), gitDir, "objects", "info", "alternates"), "元のリポジトリを参照しないこと")
	git(t, one, "switch", "--quiet", "-c", "feature/x")
	done := commit(t, one, "b.txt", "2")
	require.NoError(t, os.WriteFile(filepath.Join(one, "draft.txt"), []byte("x"), 0o600))
	assert.Equal(t, "feature/x\n1\n1", strings.ReplaceAll(strings.TrimSpace(inGuest(t, s, inspectScript, s.tree("one"), "one")), " ", ""))
	created, err := os.Stat(filepath.Join(s.sharedDir(), gitDir))
	require.NoError(t, err)

	// 手元で進めてから、2つ目の会話を始める。
	second := commit(t, local, "c.txt", "3")
	git(t, local, "branch", "-D", "old")
	_, two := openTree(t, c, r, "two")
	again, err := os.Stat(filepath.Join(s.sharedDir(), gitDir))
	require.NoError(t, err)
	assert.True(t, os.SameFile(created, again), "複製を作り直さないこと")
	assert.Equal(t, second, git(t, two, "rev-parse", "HEAD"), "手元で増えたコミットから始めること")
	assert.Equal(t, second, git(t, two, "rev-parse", "local/main"))
	_, err = hostGit(t.Context(), two, nil, "rev-parse", "--verify", "--quiet", "local/old")
	assert.Error(t, err, "手元で消したブランチは消えること")
	assert.Equal(t, done, git(t, two, "rev-parse", "feature/x"), "前の会話のブランチが見えること")
	assert.Empty(t, git(t, two, "status", "--porcelain"))
	assert.FileExists(t, filepath.Join(two, "c.txt"))
	assert.NoFileExists(t, filepath.Join(two, "draft.txt"), "コミットしていない変更は、会話ごとに分けること")

	// 変わっていなければ何も渡さず、途中の作業はそのまま残る。
	openTree(t, c, r, "one")
	assert.Zero(t, size(t, s, bundleName))
	assert.Zero(t, size(t, s, refsName))
	assert.FileExists(t, filepath.Join(one, "draft.txt"))
	assert.Equal(t, done, git(t, one, "rev-parse", "HEAD"))

	// 手元への取り込み
	r.Tree = "one"
	assert.True(t, c.CanImport(sessionID, r))
	branches, err := c.ImportBranches(t.Context(), sessionID, r)
	require.NoError(t, err)
	assert.Equal(t, []string{"claude/feature/x"}, branches)
	assert.Equal(t, done, git(t, local, "rev-parse", "claude/feature/x"))
	assert.Equal(t, second, git(t, local, "rev-parse", "HEAD"), "今のブランチを変えないこと")

	// ブランチを切らずにコミットしても取り込める。
	loose := commit(t, two, "d.txt", "4")
	inGuest(t, s, inspectScript, s.tree("two"), "two")
	r.Tree = "two"
	branches, err = c.ImportBranches(t.Context(), sessionID, r)
	require.NoError(t, err)
	assert.Equal(t, []string{"claude/two"}, branches)
	assert.Equal(t, loose, git(t, local, "rev-parse", "claude/two"))

	// 手元で履歴を書き換えて掃除した後でも、続けられる。
	git(t, local, "checkout", "--quiet", "--orphan", "fresh")
	third := commit(t, local, "e.txt", "5")
	for _, b := range []string{"main", "claude/feature/x", "claude/two"} {
		git(t, local, "branch", "-D", b)
	}
	git(t, local, "worktree", "remove", "--force", worktree)
	git(t, local, "update-ref", "-d", "refs/remotes/origin/main")
	git(t, local, "-c", "gc.reflogExpire=now", "-c", "gc.reflogExpireUnreachable=now", "gc", "--quiet", "--prune=now")
	_, three := openTree(t, c, r, "three")
	assert.Equal(t, third, git(t, three, "rev-parse", "HEAD"))
	assert.Empty(t, git(t, three, "status", "--porcelain"))

	for _, bad := range []session.CodeRepository{{}, {Path: "/etc"}, {Path: worktree}, {GitHub: "../x"}, {GitHub: "a/b/c"}, {GitHub: "-x/y"}, {Path: local, GitHub: "a/b"}, {Path: local, Tree: "../x"}} {
		assert.ErrorIs(t, c.ValidateRepository(bad), ErrRepository, "%+v", bad)
	}
}

func TestRepository_ImportDoesNotFollowLinks(t *testing.T) {
	c := newTestClient(t, "")
	local := filepath.Join(t.TempDir(), "app")
	newRepo(t, local)
	useProjects(t, c, local)
	r := session.CodeRepository{Path: local, Tree: "one"}
	s, _ := openTree(t, c, r, "one")
	secret := filepath.Join(t.TempDir(), "secret")
	require.NoError(t, os.WriteFile(secret, []byte("x"), 0o600))
	// VMの中のプログラムが、ホストの別の場所を指すリンクを置いた。
	require.NoError(t, os.Symlink(secret, filepath.Join(s.sharedDir(), outDir, "one.bundle")))
	assert.False(t, c.CanImport(sessionID, r))
	_, err := c.ImportBranches(t.Context(), sessionID, r)
	require.ErrorIs(t, err, ErrFileNotFound)
}

func TestRepositories_CleansOldTrees(t *testing.T) {
	c := newTestClient(t, "")
	local := filepath.Join(t.TempDir(), "app")
	newRepo(t, local)
	useProjects(t, c, local)
	r := session.CodeRepository{Path: local}
	s, saved := openTree(t, c, r, "saved")
	_, dirty := openTree(t, c, r, "dirty")
	_, recent := openTree(t, c, r, "recent")
	c.repos.touch(s, "saved", &session.DelegationRepository{Branch: "feature/x", Commits: 1})
	c.repos.touch(s, "dirty", &session.DelegationRepository{Uncommitted: 1})

	c.repos.clean(time.Now().Add(treeLifetime - time.Hour))
	assert.DirExists(t, saved)
	later := time.Now().Add(treeLifetime + time.Hour)
	state := s.state()
	state.Trees["recent"] = treeState{UsedAt: later}
	require.NoError(t, s.saveState(state))
	c.repos.clean(later)
	assert.NoDirExists(t, saved)
	assert.DirExists(t, dirty, "失われる変更のあるものは残すこと")
	assert.DirExists(t, recent)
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
	_, tree := openTree(t, c, r, "one")
	assert.Equal(t, first, git(t, tree, "rev-parse", "HEAD"))
	assert.Equal(t, first, git(t, tree, "rev-parse", "origin/main"))
	assert.False(t, c.CanImport(sessionID, r))
	bundle := filepath.Join(store, "me", "app.bundle")
	saved, err := os.Stat(bundle)
	require.NoError(t, err)

	// 変わっていなければ、保存し直さない。
	_, err = c.mirror(t.Context(), "me/app", nil)
	require.NoError(t, err)
	again, err := os.Stat(bundle)
	require.NoError(t, err)
	assert.Equal(t, saved.ModTime(), again.ModTime())

	// ディスクが残らない環境で起動し直しても、保存した分は取得し直さず、差分だけを取りに行く。
	second := commit(t, remote, "b.txt", "2")
	fresh := open()
	path, err := fresh.mirror(t.Context(), "me/app", nil)
	require.NoError(t, err)
	assert.Equal(t, second, git(t, path, "rev-parse", "main"))
	heads := git(t, path, "bundle", "list-heads", bundle)
	assert.Contains(t, heads, second, "増えた分も保存すること")

	require.NoError(t, os.Rename(remote, remote+"-gone"))
	last := open()
	_, err = last.mirror(t.Context(), "me/app", nil)
	require.Error(t, err, "取得できなければ、古いまま進めないこと")
	assert.DirExists(t, filepath.Join(last.env.dir, "repos", "me", "app.git"), "保存したファイルから復元していること")
}
