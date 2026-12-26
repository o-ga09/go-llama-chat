package claude

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/atomicfile"
	"github.com/o-ga09/go-llama-chat/internal/session"
)

// ErrRepository は、指定したリポジトリを使えないことを表す。
var ErrRepository = errors.New("repository is not available")

const (
	// baseRef は、作業を始めたときのコミットを覚えておく参照。
	baseRef = "refs/go-llama-chat/base"
	// bundleFile は、作業したブランチをVMから受け取るためのファイル。
	bundleFile = ".go-llama-chat.bundle"
	// importPrefix は、手元のリポジトリに取り込むブランチの名前の先頭。
	importPrefix = "claude/"
)

var githubName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_-][A-Za-z0-9._-]*$`)

// LocalRepository は、このパソコンにあるリポジトリ。
type LocalRepository struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

// Repositories は、普段のClaude Codeで使ったことのあるリポジトリを、最近使った順に返す。
func (c *Client) Repositories() []LocalRepository {
	var config struct {
		Projects map[string]json.RawMessage `json:"projects"`
	}
	if !readJSON(c.mcpConfig, &config) {
		return []LocalRepository{}
	}
	type used struct {
		LocalRepository
		at time.Time
	}
	var found []used
	for path := range config.Projects {
		// worktreeの .git はファイルなので、元のリポジトリだけが残る。
		if info, err := os.Stat(filepath.Join(path, ".git")); err != nil || !info.IsDir() || !filepath.IsAbs(path) {
			continue
		}
		u := used{LocalRepository: LocalRepository{Path: path, Name: filepath.Base(path)}}
		if info, err := os.Stat(filepath.Join(path, ".git", "index")); err == nil {
			u.at = info.ModTime()
		}
		found = append(found, u)
	}
	slices.SortFunc(found, func(a, b used) int { return b.at.Compare(a.at) })
	repositories := make([]LocalRepository, len(found))
	for i, u := range found {
		repositories[i] = u.LocalRepository
	}
	return repositories
}

// ValidateRepository は、一覧にある手元のリポジトリか、GitHubの「所有者/名前」だけを認める。
func (c *Client) ValidateRepository(r session.CodeRepository) error {
	switch {
	case r.Path != "" && r.GitHub == "":
		if slices.ContainsFunc(c.Repositories(), func(l LocalRepository) bool { return l.Path == r.Path }) {
			return nil
		}
	case r.GitHub != "" && r.Path == "":
		if githubName.MatchString(r.GitHub) {
			return nil
		}
	}
	return ErrRepository
}

func repositoryDir(r session.CodeRepository) string {
	if r.Path != "" {
		return safeFileName(filepath.Base(r.Path))
	}
	return safeFileName(filepath.Base(r.GitHub))
}

// checkout は、リポジトリの独立した複製を作業場所に置く。すでにあれば何もしない。
//
// worktreeにすると、VMの中から元のリポジトリの中身が必要になる。複製なら、VMの中で何が起きても
// 元のリポジトリは変わらない。オブジェクトは手元から写すので、ダウンロードはしない。
func (c *Client) checkout(ctx context.Context, sessionID string, r session.CodeRepository) error {
	if err := c.ValidateRepository(r); err != nil {
		return err
	}
	dir, err := c.Workspaces.dir(sessionID)
	if err != nil {
		return err
	}
	target := filepath.Join(dir, repositoryDir(r))
	if _, err := os.Lstat(target); err == nil {
		return nil
	}
	source, remote := r.Path, ""
	if source == "" {
		if source, err = c.mirror(ctx, r.GitHub); err != nil {
			return err
		}
	}
	if remote, err = hostGit(ctx, source, nil, "remote", "get-url", "origin"); err != nil {
		remote = "" // リモートのないリポジトリ
	}
	// VMが見ているフォルダーの外で作り終えてから移す。途中のものに、VMの中から手を加えさせない。
	tmp, err := os.MkdirTemp(c.Workspaces.root, ".checkout-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	clone := filepath.Join(tmp, "repo")
	if _, err := hostGit(ctx, tmp, nil, "clone", "--quiet", "--local", "--no-hardlinks", "--origin", "source", source, clone); err != nil {
		return err
	}
	steps := [][]string{
		{"remote", "remove", "source"},
		{"update-ref", baseRef, "HEAD"},
	}
	if remote = strings.TrimSpace(remote); remote != "" {
		steps = append(steps, []string{"remote", "add", "origin", remote})
		if r.Path != "" {
			steps = append(steps, []string{"fetch", "--quiet", "--no-tags", source, "+refs/remotes/origin/*:refs/remotes/origin/*"})
		}
	}
	for _, args := range steps {
		if _, err := hostGit(ctx, clone, nil, args...); err != nil && args[0] != "update-ref" { // コミットがまだないリポジトリもある
			return err
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Rename(clone, target)
}

// hostGit は、ホストのgitを実行する。
func hostGit(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_LFS_SKIP_SMUDGE=1")
	cmd.Env = append(cmd.Env, env...)
	stderr := &tail{limit: maxStderrBytes}
	cmd.Stderr = stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, stderr)
	}
	return string(out), nil
}

// mirror は、GitHubのリポジトリを手元に写し、そのパスを返す。2回目からは差分だけを取得する。
//
// クラウドのようにディスクが残らない環境では、RepoStoreに1つのファイルとして保存し、次の起動で使う。
func (c *Client) mirror(ctx context.Context, name string) (string, error) {
	c.mirrors.Lock()
	defer c.mirrors.Unlock()
	var env []string
	if token := c.github.credential(ctx); token != "" {
		// 引数に書くと、ほかのプロセスから見えてしまう。
		env = []string{
			"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.https://github.com/.extraHeader",
			"GIT_CONFIG_VALUE_0=Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token)),
		}
	}
	path := filepath.Join(c.env.dir, "repos", filepath.FromSlash(name)+".git")
	saved := ""
	if c.repoStore != "" {
		saved = filepath.Join(c.repoStore, filepath.FromSlash(name)+".bundle")
	}
	if _, err := os.Stat(path); err != nil {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return "", err
		}
		source := c.githubURL + name
		if saved != "" {
			if _, err := os.Stat(saved); err == nil {
				source = saved
			}
		}
		tmp, err := os.MkdirTemp(filepath.Dir(path), ".tmp-")
		if err != nil {
			return "", err
		}
		defer func() { _ = os.RemoveAll(tmp) }()
		if _, err := hostGit(ctx, tmp, env, "clone", "--quiet", "--mirror", source, "repo"); err != nil {
			return "", err
		}
		clone := filepath.Join(tmp, "repo")
		if _, err := hostGit(ctx, clone, nil, "remote", "set-url", "origin", c.githubURL+name); err != nil {
			return "", err
		}
		if err := os.Rename(clone, path); err != nil {
			return "", err
		}
	}
	if _, err := hostGit(ctx, path, env, "fetch", "--quiet", "--prune", "origin"); err != nil {
		return "", err
	}
	if saved == "" {
		return path, nil
	}
	return path, storeBundle(ctx, path, saved)
}

// storeBundle は、保存した後に変わっていれば、リポジトリを1つのファイルにして保存する。
func storeBundle(ctx context.Context, mirror, saved string) error {
	refs, err := hostGit(ctx, mirror, nil, "for-each-ref", "--format=%(objectname) %(refname)")
	if err != nil {
		return err
	}
	if heads, err := hostGit(ctx, mirror, nil, "bundle", "list-heads", saved); err == nil {
		known := strings.Split(strings.TrimSpace(heads), "\n")
		if !slices.ContainsFunc(strings.Split(strings.TrimSpace(refs), "\n"), func(ref string) bool { return !slices.Contains(known, ref) }) {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(saved), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp("", "bundle-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Close(); err != nil {
		return err
	}
	if _, err := hostGit(ctx, mirror, nil, "bundle", "create", "--quiet", tmp.Name(), "--all"); err != nil {
		return err
	}
	f, err := os.Open(tmp.Name())
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return atomicfile.WriteFrom(saved, f)
}

// inspectScript は、作業後のリポジトリの状態を1行ずつ出し、ブランチを1つのファイルにまとめる。
//
// VMの中で手を加えられたリポジトリをホストのgitで開くと、設定に書かれたコマンドを実行してしまう
// ことがある。必ずVMの中で調べ、ホストではデータとしてだけ扱う。
const inspectScript = `cd "$1" || exit 1
git rev-parse --abbrev-ref HEAD
git rev-list --count HEAD --not ` + baseRef + ` 2>/dev/null || echo 0
git status --porcelain | wc -l
rm -f "../$2"
if [ "$(git rev-list --count --branches --not ` + baseRef + ` 2>/dev/null)" != 0 ]; then git bundle create --quiet "../$2" --branches --not ` + baseRef + `; fi`

func (l *live) inspect(ctx context.Context, r session.CodeRepository) (*session.DelegationRepository, error) {
	res, err := l.vm.Exec(ctx, "sh", "-c", inspectScript, "sh", guestWorkDir+"/"+repositoryDir(r), bundleFile)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(res.Stdout), "\n")
	if res.ExitCode != 0 || len(lines) < 3 {
		return nil, fmt.Errorf("inspect repository: exit code %d: %s", res.ExitCode, res.Stderr)
	}
	commits, _ := strconv.Atoi(strings.TrimSpace(lines[1]))
	uncommitted, _ := strconv.Atoi(strings.TrimSpace(lines[2]))
	return &session.DelegationRepository{
		Name: repositoryDir(r), Branch: lines[0], Commits: commits, Uncommitted: uncommitted, Importable: r.Path != "" && commits > 0,
	}, nil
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
	src, err := c.Workspaces.Open(sessionID, bundleFile)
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
			continue
		}
		name := importPrefix + strings.TrimPrefix(branch, importPrefix)
		branches = append(branches, name)
		args = append(args, "+"+ref+":refs/heads/"+name)
	}
	if len(branches) == 0 {
		return nil, ErrFileNotFound
	}
	if _, err := hostGit(ctx, r.Path, nil, args...); err != nil {
		return nil, err
	}
	return branches, nil
}
