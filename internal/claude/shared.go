package claude

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/atomicfile"
	"github.com/o-ga09/go-llama-chat/internal/session"
)

const (
	guestRepoDir  = "/repo"  // 会話をまたいで使う複製と、会話ごとの作業フォルダー
	guestInboxDir = "/inbox" // 手元で増えたコミットの受け取り口。読み取り専用
	gitDir        = "git"
	treesDir      = "trees"
	outDir        = "out"
	bundleName    = "new.bundle"
	refsName      = "refs"
	headName      = "head"
	indexName     = "index"
	stagedDir     = ".files" // ホストで展開した、worktreeに入れる前のファイル
	// maxTreeFiles は、扱えるファイルの数。go-linuxでは、VMが1つのフォルダーで覚えていられるパスは
	// 65536個までで、超えるとファイルを開けなくなり、消えたように見えてしまう。
	maxTreeFiles = 60000
	// importPrefix は、手元のリポジトリに取り込むブランチの名前の先頭。
	importPrefix = "claude/"
	// treeLifetime は、使っていない作業フォルダーを残しておく期間。
	treeLifetime = 30 * 24 * time.Hour
)

// repositories は、会話をまたいで使うリポジトリの複製を、ホストのディスクに残す。
//
//	<名前>-<ハッシュ>/
//	  shared/git/          複製の本体。VMに書き込ませる
//	  shared/trees/<会話>/  会話ごとの作業フォルダー（git worktree）
//	  shared/out/          作業したブランチの受け渡し
//	  base/                作業フォルダーの元にするファイル。VMには見せない
//	  inbox/               手元で増えたコミットの受け渡し。VMからは読むだけ
//	  state.json           何を渡したか。VMには見せない
//
// VMに触れさせた後の複製は、ホストのgitで開かない。設定に書かれたコマンドを、ホストで実行してしまう
// ことがあるため。操作はすべてVMの中で行い、受け渡しにはデータだけのファイルを使う。
type repositories struct {
	root string
	mu   sync.Mutex
	lock map[string]*sync.Mutex
}

type sharedState struct {
	// Refs は、最後に渡した参照とコミット。
	Refs map[string]string `json:"refs"`
	// Trees は、会話ごとの作業フォルダーの状態。
	Trees map[string]treeState `json:"trees"`
}

type treeState struct {
	UsedAt time.Time `json:"usedAt"`
	// Dirty は、作業フォルダーを消すと失われる変更があること。
	Dirty bool `json:"dirty"`
}

// shared は、1つのリポジトリの複製。
type shared struct {
	dir  string
	name string
}

func newRepositories(root string) *repositories {
	return &repositories{root: root, lock: map[string]*sync.Mutex{}}
}

func (r *repositories) open(source session.CodeRepository) shared {
	id := sha256.Sum256([]byte(source.Path + "\n" + source.GitHub))
	name := repositoryName(source)
	return shared{dir: filepath.Join(r.root, name+"-"+hex.EncodeToString(id[:])[:12]), name: name}
}

// acquire は、同じ複製を2つの会話が同時に準備しないようにする。
func (r *repositories) acquire(s shared) (release func()) {
	r.mu.Lock()
	l := r.lock[s.dir]
	if l == nil {
		l = &sync.Mutex{}
		r.lock[s.dir] = l
	}
	r.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (s shared) sharedDir() string { return filepath.Join(s.dir, "shared") }
func (s shared) inboxDir() string  { return filepath.Join(s.dir, "inbox") }

// tree は、VMから見た会話の作業フォルダー。
func (s shared) tree(sessionID string) string {
	return guestRepoDir + "/" + treesDir + "/" + sessionID + "/" + s.name
}

func (s shared) state() sharedState {
	state := sharedState{}
	_ = readJSON(filepath.Join(s.dir, "state.json"), &state) // なければ、まだ使っていない
	if state.Refs == nil {
		state.Refs = map[string]string{}
	}
	if state.Trees == nil {
		state.Trees = map[string]treeState{}
	}
	return state
}

func (s shared) saveState(state sharedState) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(s.dir, "state.json"), data)
}

// sourceRefs は、元のリポジトリの参照を、複製での名前に直して返す。
//
// 手元のブランチは local/ の下に置く。複製のブランチは会話のためのもので、手元と混ぜない。
func sourceRefs(ctx context.Context, source string, mirror bool) (refs map[string]string, head string, err error) {
	out, err := hostGit(ctx, source, nil, "for-each-ref", "--format=%(objectname) %(refname)", "refs/heads", "refs/remotes/origin", "refs/tags")
	if err != nil {
		return nil, "", err
	}
	refs = map[string]string{}
	for line := range strings.Lines(out) {
		oid, ref, _ := strings.Cut(strings.TrimSpace(line), " ")
		if branch, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
			if strings.HasPrefix(branch, importPrefix) {
				continue // このアプリから取り込んだもの
			}
			ref = "refs/remotes/local/" + branch
			if mirror {
				ref = "refs/remotes/origin/" + branch
			}
		}
		if ref != "refs/remotes/origin/HEAD" && oid != "" {
			refs[ref] = oid
		}
	}
	head, err = hostGit(ctx, source, nil, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return nil, "", errors.New("the repository has no commits")
	}
	return refs, strings.TrimSpace(head), nil
}

// prepare は、VMを起動する前のホスト側の準備をする。初めてなら複製を作り、2回目からは増えた分だけを渡す。
// 返した state は、VMが受け取った後に保存すること。pinsのうち、まだ渡していないものも渡す。
func (s shared) prepare(ctx context.Context, source string, mirror bool, tree string, pins []string) (sharedState, error) {
	refs, head, err := sourceRefs(ctx, source, mirror)
	if err != nil {
		return sharedState{}, err
	}
	state := s.state()
	if _, err := os.Stat(filepath.Join(s.sharedDir(), gitDir)); err != nil {
		if err := s.create(ctx, source, refs); err != nil {
			return sharedState{}, err
		}
		// この後で失敗しても、次に履歴を丸ごと渡し直さずに済むよう、ここで記録しておく。
		state.Refs = refs
		if err := s.saveState(state); err != nil {
			return sharedState{}, err
		}
	}
	if err := os.MkdirAll(s.inboxDir(), 0o700); err != nil {
		return sharedState{}, err
	}
	if err := s.stage(ctx, source, head, tree); err != nil {
		return sharedState{}, err
	}
	var updates strings.Builder
	var added []string
	for ref, oid := range refs {
		if state.Refs[ref] != oid {
			fmt.Fprintf(&updates, "update %s %s\n", ref, oid)
			added = append(added, oid)
		}
	}
	for ref := range state.Refs {
		if _, ok := refs[ref]; !ok {
			fmt.Fprintf(&updates, "delete %s\n", ref)
		}
	}
	pins, err = existing(ctx, source, pins)
	if err != nil {
		return sharedState{}, err
	}
	if err := s.bundle(ctx, source, append(append(added, head), pins...), state.Refs); err != nil {
		return sharedState{}, err
	}
	state.Refs = refs
	return state, errors.Join(
		os.WriteFile(filepath.Join(s.inboxDir(), refsName), []byte(updates.String()), 0o600),
		os.WriteFile(filepath.Join(s.inboxDir(), headName), []byte(head), 0o600),
	)
}

// create は複製を作る。まだVMに見せていないので、ホストのgitで操作してよい。
func (s shared) create(ctx context.Context, source string, refs map[string]string) error {
	if err := os.MkdirAll(s.sharedDir(), 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(s.dir, ".tmp-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	clone := filepath.Join(tmp, gitDir)
	if _, err := hostGit(ctx, tmp, nil, "init", "--quiet", "--bare", clone); err != nil {
		return err
	}
	if err := copyObjects(ctx, source, clone); err != nil {
		return err
	}
	var updates strings.Builder
	for ref, oid := range refs {
		fmt.Fprintf(&updates, "update %s %s\n", ref, oid)
	}
	config := [][]string{
		// 自動の掃除で、ほかの会話が使っているものを消させない。
		{"config", "gc.auto", "0"},
		{"config", "maintenance.auto", "false"},
		// ホストで展開したファイルを、VMの中のgitにも変更なしと判断させる。
		{"config", "core.checkStat", "minimal"},
		{"config", "core.trustctime", "false"},
	}
	if remote, err := hostGit(ctx, source, nil, "remote", "get-url", "origin"); err == nil {
		config = append(config, []string{"remote", "add", "origin", strings.TrimSpace(remote)})
	}
	for _, args := range config {
		if _, err := hostGit(ctx, clone, nil, args...); err != nil {
			return err
		}
	}
	if _, err := hostGitInput(ctx, clone, updates.String(), "update-ref", "--stdin"); err != nil {
		return err
	}
	return os.Rename(clone, filepath.Join(s.sharedDir(), gitDir))
}

// copyObjects は、履歴の中身を手元から写す。ハードリンクにはしない。VMの中から元の中身を変えられてしまう。
func copyObjects(ctx context.Context, source, clone string) error {
	out, err := hostGit(ctx, source, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	from, to := filepath.Join(strings.TrimSpace(out), "objects"), filepath.Join(clone, "objects")
	_, err = os.Stat(filepath.Join(from, "info", "alternates"))
	if runtime.GOOS == "darwin" && errors.Is(err, fs.ErrNotExist) {
		// APFSのクローンなら、大きなリポジトリでも一瞬で写せて、容量も増えない。
		if exec.CommandContext(ctx, "/bin/cp", "-cRp", from+"/.", to).Run() == nil {
			return nil
		}
	}
	_, err = hostGit(ctx, clone, nil, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", source,
		"+refs/*:refs/go-llama-chat/import/*", "HEAD")
	return err
}

// bundle は、まだ渡していないコミットを1つのファイルにまとめる。なければ空のファイルにする。
func (s shared) bundle(ctx context.Context, source string, wanted []string, known map[string]string) error {
	target := filepath.Join(s.inboxDir(), bundleName)
	var revisions strings.Builder
	for _, oid := range wanted {
		revisions.WriteString(oid + "\n")
	}
	for _, oid := range slices.Collect(mapsValues(known)) {
		// 手元で履歴を書き換えて掃除すると、前に渡したコミットがなくなっていることがある。
		if _, err := hostGit(ctx, source, nil, "cat-file", "-e", oid); err == nil {
			revisions.WriteString("^" + oid + "\n")
		}
	}
	count, err := hostGitInput(ctx, source, revisions.String(), "rev-list", "--count", "--stdin")
	if err != nil {
		return err
	}
	if strings.TrimSpace(count) == "0" {
		return os.WriteFile(target, nil, 0o600)
	}
	// bundleは参照の名前を必要とするため、コミットの集まりだけを渡せるpackを使う。
	f, err := os.Create(target)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "git", "pack-objects", "--quiet", "--revs", "--stdout", "--thin", "--delta-base-offset")
	cmd.Dir, cmd.Stdin, cmd.Stdout = source, strings.NewReader(revisions.String()), f
	if err := errors.Join(cmd.Run(), f.Close()); err != nil {
		return fmt.Errorf("pack commits: %w", err)
	}
	return nil
}

// stage は、新しい作業フォルダーに入れるファイルをホストで展開する。
//
// VMのCPUでは、ファイルの多いリポジトリの展開に何十分もかかる。元のリポジトリは手元の信頼できる
// ものなので、ホストで展開してよい。
func (s shared) stage(ctx context.Context, source, head, tree string) (err error) {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	parent := "shared/" + treesDir + "/" + tree
	if _, err := root.Lstat(parent + "/" + s.name + "/.git"); err == nil {
		return nil // 前に使った作業フォルダーが残っている
	}
	list, err := hostGit(ctx, source, nil, "ls-tree", "-r", "-z", "--name-only", head)
	if err != nil {
		return err
	}
	if strings.Count(list, "\x00") > maxTreeFiles {
		return &TaskError{Message: fmt.Sprintf("リポジトリのファイルが多すぎます。扱えるのは%d個までです。", maxTreeFiles)}
	}
	tmp, err := os.MkdirTemp(s.dir, ".tmp-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()
	files, index := filepath.Join(tmp, "files"), filepath.Join(tmp, indexName)
	if runtime.GOOS == "darwin" {
		// 展開したものを1つ残しておき、会話ごとにはAPFSのクローンで写す。容量も増えない。
		base := filepath.Join(s.dir, "base")
		if err := extractTree(ctx, source, head, filepath.Join(base, "files"), filepath.Join(base, indexName)); err != nil {
			return errors.Join(err, os.RemoveAll(base))
		}
		index = filepath.Join(base, indexName)
		if out, err := exec.CommandContext(ctx, "/bin/cp", "-cRp", filepath.Join(base, "files"), files).CombinedOutput(); err != nil {
			return fmt.Errorf("copy files: %w: %s", err, out)
		}
	} else if err := extractTree(ctx, source, head, files, index); err != nil {
		return err
	}
	data, err := os.ReadFile(index)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(s.inboxDir(), indexName), data, 0o600); err != nil {
		return err
	}
	if err := root.MkdirAll(parent, 0o700); err != nil {
		return err
	}
	if err := root.RemoveAll(parent + "/" + stagedDir); err != nil {
		return err
	}
	return root.Rename(filepath.Base(tmp)+"/files", parent+"/"+stagedDir)
}

// extractTree は、headの内容を files に展開する。前に展開したものがあれば、変わったファイルだけを書き換える。
func extractTree(ctx context.Context, source, head, files, index string) error {
	if err := os.MkdirAll(files, 0o700); err != nil {
		return err
	}
	dir, err := hostGit(ctx, source, nil, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	_, err = hostGit(ctx, files, []string{"GIT_DIR=" + strings.TrimSpace(dir), "GIT_WORK_TREE=" + files, "GIT_INDEX_FILE=" + index},
		"-c", "core.fsmonitor=false", "-c", "core.sparseCheckout=false", "-c", "core.splitIndex=false", "-c", "core.bare=false",
		"read-tree", "--reset", "-u", head)
	return err
}

func mapsValues(m map[string]string) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		seen := map[string]bool{}
		for _, v := range m {
			if seen[v] {
				continue
			}
			seen[v] = true
			if !yield(v) {
				return
			}
		}
	}
}

// attachScript は、VMの中で増えたコミットを受け取り、会話の作業フォルダーを用意する。
const attachScript = `set -e
cd ` + guestRepoDir + `/` + gitDir + `
mkdir -p ../` + treesDir + ` ../` + outDir + `
[ ! -s ` + guestInboxDir + `/` + bundleName + ` ] || git index-pack --stdin --fix-thin < ` + guestInboxDir + `/` + bundleName + ` > /dev/null
[ ! -s ` + guestInboxDir + `/` + refsName + ` ] || git update-ref --stdin < ` + guestInboxDir + `/` + refsName + `
if [ ! -e "$1/.git" ]; then
  head=$(cat ` + guestInboxDir + `/` + headName + `)
  staged="$(dirname "$1")/` + stagedDir + `"
  git worktree prune
  git worktree add --quiet --no-checkout --detach "$1" "$head"
  find "$staged" -mindepth 1 -maxdepth 1 -exec mv {} "$1"/ \;
  rmdir "$staged"
  cp ` + guestInboxDir + `/` + indexName + ` "$(git -C "$1" rev-parse --absolute-git-dir)/index"
  git update-ref "refs/go-llama-chat/base/$2" "$head"
fi`

// attach は、起動したVMの中で受け取りを済ませる。
func (s shared) attach(ctx context.Context, vm *machine, sessionID string) error {
	res, err := vm.Exec(ctx, "sh", "-c", attachScript, "sh", s.tree(sessionID), sessionID)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("prepare repository: exit code %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

// inspectScript は、作業後の状態を1行ずつ出し、今のブランチを1つのファイルにまとめる。
const inspectScript = `cd "$1" || exit 1
base="refs/go-llama-chat/base/$2"
branch=$(git symbolic-ref --quiet --short HEAD || true)
commits=$(git rev-list --count HEAD --not "$base")
echo "$branch"
echo "$commits"
git status --porcelain | wc -l
out="` + guestRepoDir + `/` + outDir + `/$2.bundle"
rm -f "$out"
[ "$commits" = 0 ] || git bundle create --quiet "$out" ${branch:+"refs/heads/$branch"} $([ -n "$branch" ] || echo HEAD) --not "$base"`

func (s shared) inspect(ctx context.Context, vm *machine, sessionID string) (*session.DelegationRepository, error) {
	res, err := vm.Exec(ctx, "sh", "-c", inspectScript, "sh", s.tree(sessionID), sessionID)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(res.Stdout, "\n")
	if res.ExitCode != 0 || len(lines) < 3 {
		return nil, fmt.Errorf("inspect repository: exit code %d: %s", res.ExitCode, res.Stderr)
	}
	commits, _ := strconv.Atoi(strings.TrimSpace(lines[1]))
	uncommitted, _ := strconv.Atoi(strings.TrimSpace(lines[2]))
	return &session.DelegationRepository{Name: s.name, Branch: strings.TrimSpace(lines[0]), Commits: commits, Uncommitted: uncommitted}, nil
}

// touch は、作業フォルダーを使ったことと、消してよいかを記録する。
func (r *repositories) touch(s shared, sessionID string, d *session.DelegationRepository) {
	defer r.acquire(s)()
	state := s.state()
	// ブランチにあるコミットは、作業フォルダーを消しても複製に残る。
	state.Trees[sessionID] = treeState{UsedAt: time.Now(), Dirty: d == nil || d.Uncommitted > 0 || d.Branch == "" && d.Commits > 0}
	if err := s.saveState(state); err != nil {
		slog.Warn("save repository state", "error", err)
	}
}

// discard は、使わなかった作業フォルダーを消す。
func (r *repositories) discard(s shared, tree string) {
	defer r.acquire(s)()
	root, err := os.OpenRoot(s.sharedDir())
	if err != nil {
		return
	}
	if err := errors.Join(root.RemoveAll(treesDir+"/"+tree), root.Close()); err != nil {
		slog.Warn("remove unused worktree", "error", err)
		return
	}
	state := s.state()
	delete(state.Trees, tree)
	if err := s.saveState(state); err != nil {
		slog.Warn("save repository state", "error", err)
	}
}

// clean は、長く使っていない作業フォルダーのうち、失われる変更のないものを消す。
func (r *repositories) clean(now time.Time) {
	entries, err := os.ReadDir(r.root)
	if err != nil {
		return
	}
	for _, e := range entries {
		s := shared{dir: filepath.Join(r.root, e.Name())}
		func() {
			defer r.acquire(s)()
			state, changed := s.state(), false
			for id, tree := range state.Trees {
				if tree.Dirty || now.Sub(tree.UsedAt) < treeLifetime || !sessionIDPattern.MatchString(id) {
					continue
				}
				root, err := os.OpenRoot(s.sharedDir())
				if err != nil {
					return
				}
				err = errors.Join(root.RemoveAll(treesDir+"/"+id), root.Close())
				if err != nil {
					slog.Warn("remove old worktree", "error", err)
					continue
				}
				delete(state.Trees, id)
				changed = true
			}
			if changed {
				if err := s.saveState(state); err != nil {
					slog.Warn("save repository state", "error", err)
				}
			}
		}()
	}
}

// openBundle は、作業したブランチのファイルを開く。
func (s shared) openBundle(sessionID string) (*os.File, error) {
	if !sessionIDPattern.MatchString(sessionID) {
		return nil, ErrFileNotFound
	}
	root, err := os.OpenRoot(s.sharedDir())
	if err != nil {
		return nil, ErrFileNotFound
	}
	defer func() { _ = root.Close() }()
	return openRegular(root, outDir+"/"+sessionID+".bundle")
}

// CanImport は、手元に取り込めるコミットがあるかを返す。
func (c *Client) CanImport(sessionID string, r session.CodeRepository) bool {
	if r.Path == "" {
		return false
	}
	f, err := c.repos.open(r).openBundle(treeOf(sessionID, &r))
	if err != nil {
		return false
	}
	return f.Close() == nil
}

// ImportBranches は、作業したブランチを手元のリポジトリに「claude/<名前>」として取り込み、その名前を返す。
// 作業中のファイルや、今のブランチは変えない。
func (c *Client) ImportBranches(ctx context.Context, sessionID string, r session.CodeRepository) ([]string, error) {
	if r.Path == "" {
		return nil, ErrRepository
	}
	if err := c.ValidateRepository(r); err != nil {
		return nil, err
	}
	tree := treeOf(sessionID, &r)
	src, err := c.repos.open(r).openBundle(tree)
	if err != nil {
		return nil, err
	}
	defer func() { _ = src.Close() }()
	tmp, err := os.CreateTemp("", "bundle-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = io.Copy(tmp, src)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return nil, err
	}
	heads, err := hostGit(ctx, r.Path, nil, "bundle", "list-heads", tmp.Name())
	if err != nil {
		return nil, err
	}
	var branches []string
	args := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", tmp.Name()}
	for line := range strings.SplitSeq(strings.TrimSpace(heads), "\n") {
		_, ref, _ := strings.Cut(line, " ")
		branch, ok := strings.CutPrefix(ref, "refs/heads/")
		if !ok {
			branch = tree // ブランチを切らずにコミットした
		}
		name := importPrefix + strings.TrimPrefix(branch, importPrefix)
		branches = append(branches, name)
		args = append(args, "+"+ref+":refs/heads/"+name)
	}
	if _, err := hostGit(ctx, r.Path, nil, args...); err != nil {
		return nil, err
	}
	return branches, nil
}
