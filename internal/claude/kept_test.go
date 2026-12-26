package claude

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/session"
	"github.com/o-ga09/go-llama-chat/internal/storage"
)

// guestOn は、VMの中で動かすスクリプトを、パスだけ置き換えてホストで動かす。
func guestOn(s shared) guestExec {
	paths := strings.NewReplacer(guestRepoDir+"/", s.sharedDir()+"/", guestInboxDir+"/", s.inboxDir()+"/")
	return func(ctx context.Context, input, script string, args ...string) (string, error) {
		full := []string{"-c", paths.Replace(script), "sh"}
		for _, a := range args {
			full = append(full, paths.Replace(a))
		}
		cmd := exec.CommandContext(ctx, "sh", full...)
		stderr := &strings.Builder{}
		cmd.Stdin, cmd.Stderr = strings.NewReader(input), stderr
		out, err := cmd.Output()
		if err != nil {
			return "", errors.New(err.Error() + ": " + stderr.String())
		}
		return string(out), nil
	}
}

// keptJobs は、保存先とGitHubだけが残る、続けて動くジョブを再現する。
type keptJobs struct {
	t         *testing.T
	remote    string
	data      storage.Store
	repoStore string
}

func newKeptJobs(t *testing.T) *keptJobs {
	remotes := t.TempDir()
	j := &keptJobs{t: t, remote: filepath.Join(remotes, "me", "app"), data: storage.NewDir(t.TempDir()), repoStore: t.TempDir()}
	newRepo(t, j.remote)
	return j
}

type keptJob struct {
	*keptJobs
	c *Client
}

func (j *keptJobs) start() *keptJob {
	c := newTestClient(j.t, "")
	c.githubURL, c.repoStore = filepath.Dir(filepath.Dir(j.remote))+"/", j.repoStore
	c.kept = newKeptRepositories(j.data)
	c.cache = newPackageCache(j.data, c.guestCacheDir())
	return &keptJob{j, c}
}

var keptRepo = session.CodeRepository{GitHub: "me/app"}

// open は、start と同じ順に受け渡しを行い、作業フォルダーのパスを返す。
func (j *keptJob) open(sessionID string) string {
	j.t.Helper()
	ctx := j.t.Context()
	s := j.c.repos.open(keptRepo)
	kept, err := j.c.kept.open(ctx, s, keptRepo)
	require.NoError(j.t, err)
	source, mirror, err := j.c.repositorySource(ctx, keptRepo, kept.pins())
	require.NoError(j.t, err)
	state, err := s.prepare(ctx, source, mirror, sessionID, kept.pins())
	require.NoError(j.t, err)
	inGuest(j.t, s, attachScript, s.tree(sessionID), sessionID)
	require.NoError(j.t, s.saveState(state))
	require.NoError(j.t, kept.restore(ctx, guestOn(s), s, sessionID, sessionID))
	return filepath.Join(s.sharedDir(), treesDir, sessionID, s.name)
}

func (j *keptJob) save(sessionID string, final bool) {
	j.t.Helper()
	s := j.c.repos.open(keptRepo)
	require.NoError(j.t, j.c.kept.save(j.t.Context(), guestOn(s), s, sessionID, sessionID, final))
}

func (j *keptJobs) state() keptState {
	j.t.Helper()
	state, err := readKeptState(j.t.Context(), j.data, path.Join(keptDir, "me/app"))
	require.NoError(j.t, err)
	return state
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	require.NoError(t, err)
	return string(data)
}

func TestKept_CarriesWorkToNextJob(t *testing.T) {
	jobs := newKeptJobs(t)
	job := jobs.start()
	one := job.open("one")
	git(t, one, "switch", "--quiet", "-c", "feature/x")
	done := commit(t, one, "b.txt", "2")
	write(t, one, ".gitignore", "*.log\n")
	write(t, one, "a.txt", "staged")
	git(t, one, "add", "a.txt")
	write(t, one, "a.txt", "unstaged")
	write(t, one, "日本 語.txt", "new")
	write(t, one, "x.log", "ignored")
	require.NoError(t, os.Remove(filepath.Join(one, "b.txt")))
	before := git(t, one, "status", "--porcelain")
	job.save("one", true)
	assert.Equal(t, before, git(t, one, "status", "--porcelain"), "作業中のインデックスに触れないこと")

	next := jobs.start()
	again := next.open("one")
	assert.Equal(t, before, git(t, again, "status", "--porcelain"))
	assert.Equal(t, "feature/x", git(t, again, "branch", "--show-current"))
	assert.Equal(t, done, git(t, again, "rev-parse", "HEAD"))
	assert.Equal(t, "unstaged", read(t, again, "a.txt"))
	assert.Equal(t, "staged", git(t, again, "show", ":a.txt"))
	assert.Equal(t, "new", read(t, again, "日本 語.txt"))
	assert.NoFileExists(t, filepath.Join(again, "x.log"))
	s := next.c.repos.open(keptRepo)
	assert.Equal(t, "feature/x\n1\n4", strings.ReplaceAll(strings.TrimSpace(inGuest(t, s, inspectScript, s.tree("one"), "one")), " ", ""),
		"作業を始めたコミットから数えること")

	// ほかの会話
	two := next.open("two")
	assert.Equal(t, done, git(t, two, "rev-parse", "feature/x"), "前のジョブのブランチが見えること")
	assert.Empty(t, git(t, two, "status", "--porcelain"))

	// 変わっていなければ、保存し直さない。
	packs := len(jobs.state().Packs)
	next.save("one", false)
	assert.Len(t, jobs.state().Packs, packs)
	git(t, again, "branch", "-m", "feature/y")
	next.save("one", false)
	assert.Equal(t, map[string]string{"refs/heads/feature/y": done}, jobs.state().Refs, "消したブランチは消えること")
}

func TestKept_SurvivesCommitsRemovedFromGitHub(t *testing.T) {
	jobs := newKeptJobs(t)
	git(t, jobs.remote, "switch", "--quiet", "-c", "topic")
	base := commit(t, jobs.remote, "topic.txt", "1")
	job := jobs.start()
	one := job.open("one")
	done := commit(t, one, "b.txt", "2")
	job.save("one", true)

	// ブランチが消え、GitHubからは、元にしたコミットを取得できなくなった。
	git(t, jobs.remote, "switch", "--quiet", "main")
	git(t, jobs.remote, "branch", "-D", "topic")
	for range 2 { // 保存したファイルにも残り続けること
		again := jobs.start().open("one")
		assert.Equal(t, done, git(t, again, "rev-parse", "HEAD"))
		assert.Equal(t, base, git(t, again, "rev-parse", "HEAD^"))
		git(t, again, "fsck", "--connectivity-only", "--no-dangling")
	}
}

func TestKept_ConcurrentJobsLoseNothing(t *testing.T) {
	jobs := newKeptJobs(t)
	first := jobs.start()
	tree := first.open("base")
	git(t, tree, "switch", "--quiet", "-c", "shared")
	commit(t, tree, "base.txt", "0")
	first.save("base", true)

	left, right := jobs.start(), jobs.start()
	a, b := left.open("aaa"), right.open("bbb")
	git(t, a, "switch", "--quiet", "shared")
	git(t, b, "switch", "--quiet", "shared")
	fromA, fromB := commit(t, a, "a2.txt", "a"), commit(t, b, "b2.txt", "b")
	// 同じ会話も、両方のジョブで進んだ。
	sameA, sameB := left.open("base"), right.open("base")
	write(t, sameA, "draft.txt", "a")
	write(t, sameB, "draft.txt", "b")
	left.save("aaa", true)
	right.save("bbb", true)
	left.save("base", true)
	right.save("base", true)
	right.save("bbb", true)

	last := jobs.start()
	restored := last.open("bbb")
	assert.Equal(t, fromA, git(t, restored, "rev-parse", "shared"))
	assert.Equal(t, fromB, git(t, restored, "rev-parse", "shared-bbb"), "同じブランチの変更は、別の名前で残すこと")
	assert.Equal(t, "shared-bbb", git(t, restored, "branch", "--show-current"))
	assert.Empty(t, git(t, restored, "status", "--porcelain"))
	assert.Equal(t, "b", read(t, last.open("base"), "draft.txt"))
	recovered := git(t, restored, "for-each-ref", "--format=%(refname)", "refs/heads/recovered")
	require.NotEmpty(t, recovered)
	assert.Equal(t, "a", git(t, restored, "show", recovered+":draft.txt"))
}

func TestKept_RepacksAndCleans(t *testing.T) {
	jobs := newKeptJobs(t)
	job := jobs.start()
	one := job.open("one")
	var tip string
	for i := range maxKeptPacks + 1 {
		tip = commit(t, one, "n.txt", strconv.Itoa(i))
		job.save("one", false)
	}
	assert.Len(t, jobs.state().Packs, 1)
	entries, err := jobs.data.Walk(t.Context(), keptDir)
	require.NoError(t, err)
	assert.Len(t, entries, 2, "まとめ直す前のpackを消すこと")
	assert.Equal(t, tip, git(t, jobs.start().open("one"), "rev-parse", "HEAD"))

	git(t, one, "switch", "--quiet", "-c", "done")
	job.save("one", true)
	two := job.open("two")
	write(t, two, "draft.txt", "x")
	job.save("two", true)
	require.NoError(t, jobs.data.Create(t.Context(), keptDir+"/me/app/packs/orphan.pack", strings.NewReader("x")))
	require.NoError(t, job.c.kept.clean(t.Context(), time.Now().Add(time.Hour)))
	assert.Len(t, jobs.state().Trees, 2)
	require.NoError(t, job.c.kept.clean(t.Context(), time.Now().Add(treeLifetime+time.Hour)))
	state := jobs.state()
	assert.NotContains(t, state.Trees, "one")
	assert.Contains(t, state.Trees, "two", "失われる変更のあるものは残すこと")
	assert.Equal(t, tip, state.Refs["refs/heads/done"])
	_, err = jobs.data.Read(t.Context(), keptDir+"/me/app/packs/orphan.pack")
	require.ErrorIs(t, err, os.ErrNotExist)
	assert.Equal(t, "x", read(t, jobs.start().open("two"), "draft.txt"))
}

func TestParseGuestWork_RejectsUnexpectedOutput(t *testing.T) {
	oid := strings.Repeat("a", 40)
	valid := "base " + oid + "\nhead " + oid + "\nstaged " + oid + "\nwork " + oid + "\n"
	_, err := parseGuestWork(valid)
	require.NoError(t, err)
	for _, bad := range []string{"", valid + "ref " + oid + " refs/remotes/origin/main\n", valid + "ref x refs/heads/a\n", valid + "branch ../x\n"} {
		_, err := parseGuestWork(bad)
		assert.Error(t, err, "%q", bad)
	}
}

func TestJobClient_CarriesFilesAndCacheToNextJob(t *testing.T) {
	const script = readLine + initLine + `
if [ -f result.txt ]; then
  cat result.txt bin/run /cache/go-mod/m/a.txt > all.txt
  [ -x bin/run ] && [ -L link ] && [ ! -e node_modules ] && echo ok >> all.txt
else
  mkdir -p bin node_modules /cache/go-mod/m
  echo one > result.txt; echo two > bin/run; chmod 755 bin/run; ln -s /etc/passwd link
  echo x > node_modules/x.js; echo three > /cache/go-mod/m/a.txt
fi
` + resultLine
	c := newTestClient(t, script)
	asJob(c)
	_, err := c.Run(t.Context(), manualTask("一"), func(Event) {})
	require.NoError(t, err)
	_, err = c.Workspaces.data.Read(t.Context(), cacheName("go-mod"))
	require.ErrorIs(t, err, os.ErrNotExist, "使っている途中のキャッシュは保存しないこと")
	require.NoError(t, c.Close())

	next := newTestClient(t, script)
	next.Workspaces.data = c.Workspaces.data
	asJob(next)
	result, err := next.Run(t.Context(), manualTask("二"), func(Event) {})
	require.NoError(t, err)
	assert.Equal(t, []session.DelegationFile{{Path: "all.txt", Size: 17}}, result.Files, "引き継いだだけのファイルは、作ったものに含めないこと")
	assert.Equal(t, "one\ntwo\nthree\nok\n", read(t, next.Workspaces.Dir(sessionID), "all.txt"))
}

func TestRun_StopsWhenKeptFilesCannotBeRestored(t *testing.T) {
	c := newTestClient(t, loopScript)
	asJob(c)
	name := keptWorkName(sessionID)
	require.NoError(t, c.Workspaces.data.Create(t.Context(), name, strings.NewReader("broken")))
	_, err := c.Run(t.Context(), manualTask("x"), func(Event) {})
	require.Error(t, err)
	assert.False(t, c.Workspaces.Exists(sessionID))
	raw, err := c.Workspaces.data.Read(t.Context(), name)
	require.NoError(t, err)
	assert.Equal(t, "broken", string(raw), "残してあったものを上書きしないこと")
}

func TestPackageCache_DropsWhatIsTooLarge(t *testing.T) {
	data := storage.NewDir(t.TempDir())
	p := newPackageCache(data, t.TempDir())
	p.restore(t.Context())
	for _, name := range []string{"go-mod", "go-build"} {
		require.NoError(t, os.Mkdir(filepath.Join(p.dir, name), 0o700))
		write(t, filepath.Join(p.dir, name), "a", "12345")
	}
	require.NoError(t, p.save(t.Context()))
	_, err := data.Read(t.Context(), cacheName("go-build"))
	require.NoError(t, err)

	before := maxCacheBytes
	maxCacheBytes = 8
	t.Cleanup(func() { maxCacheBytes = before })
	require.NoError(t, p.save(t.Context()))
	_, err = data.Read(t.Context(), cacheName("go-mod"))
	require.NoError(t, err)
	_, err = data.Read(t.Context(), cacheName("go-build"))
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestWorkspaces_CleansUnusedConversations(t *testing.T) {
	data := storage.NewDir(t.TempDir())
	w := &Workspaces{data: data}
	for _, name := range []string{keptWorkName("a"), storedDir + "/a/dlg-1/x.txt", storedDir + "/b/dlg-1/x.txt"} {
		require.NoError(t, data.Create(t.Context(), name, strings.NewReader("x")))
	}
	require.NoError(t, w.clean(t.Context(), time.Now().Add(treeLifetime-time.Hour)))
	stored, err := w.Stored(t.Context(), "a")
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{storedDir + "/a/dlg-1/x.txt": true}, stored)
	require.NoError(t, w.clean(t.Context(), time.Now().Add(treeLifetime+time.Hour)))
	entries, err := data.Walk(t.Context(), ".go-llama-chat")
	require.NoError(t, err)
	assert.Empty(t, entries)
}
