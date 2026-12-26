package claude

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/atomicfile"
	"github.com/o-ga09/go-llama-chat/internal/session"
)

// ErrRepository は、指定したリポジトリを使えないことを表す。
var ErrRepository = errors.New("repository is not available")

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
	if readJSON(c.mcpConfig, &config) != nil {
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
	if r.Tree != "" && !sessionIDPattern.MatchString(r.Tree) {
		return ErrRepository
	}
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

// repositoryName は、画面とフォルダーに使う名前。
func repositoryName(r session.CodeRepository) string {
	if r.Path != "" {
		return safeFileName(filepath.Base(r.Path))
	}
	return safeFileName(filepath.Base(r.GitHub))
}

// hostGit は、ホストのgitを実行する。
func hostGit(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	return runGit(ctx, dir, env, "", args...)
}

func hostGitInput(ctx context.Context, dir, input string, args ...string) (string, error) {
	return runGit(ctx, dir, nil, input, args...)
}

func runGit(ctx context.Context, dir string, env []string, input string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Stdin = strings.NewReader(input)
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

// repositorySource は、複製の元にするリポジトリのパスを返す。mirrorは、GitHubから取得したものであること。
// pinsは、GitHubから消えていても残しておくコミット。
func (c *Client) repositorySource(ctx context.Context, r session.CodeRepository, pins []string) (path string, mirror bool, err error) {
	if err := c.ValidateRepository(r); err != nil {
		return "", false, err
	}
	if r.Path != "" {
		return r.Path, false, nil
	}
	path, err = c.mirror(ctx, r.GitHub, pins)
	return path, true, err
}

// mirror は、GitHubのリポジトリを手元に写し、そのパスを返す。2回目からは差分だけを取得する。
//
// クラウドのようにディスクが残らない環境では、RepoStoreに1つのファイルとして保存し、次の起動で使う。
func (c *Client) mirror(ctx context.Context, name string, pins []string) (string, error) {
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
	if err := pin(ctx, path, pins); err != nil {
		return "", err
	}
	if saved == "" {
		return path, nil
	}
	return path, storeBundle(ctx, path, saved)
}

// pin は、コミットに名前を付け、storeBundle で保存するものに含める。もうないものは飛ばす。
// 前に付けた名前は、GitHubにないので、取得のたびに消えている。
func pin(ctx context.Context, mirror string, oids []string) error {
	oids, err := existing(ctx, mirror, oids)
	if err != nil || len(oids) == 0 {
		return err
	}
	var updates strings.Builder
	for _, oid := range oids {
		fmt.Fprintf(&updates, "update refs/go-llama-chat/pin/%s %s\n", oid, oid)
	}
	_, err = hostGitInput(ctx, mirror, updates.String(), "update-ref", "--stdin")
	return err
}

// existing は、リポジトリにあるコミットだけを返す。
func existing(ctx context.Context, repo string, oids []string) ([]string, error) {
	if len(oids) == 0 {
		return nil, nil
	}
	out, err := hostGitInput(ctx, repo, strings.Join(oids, "\n")+"\n", "cat-file", "--batch-check=%(objecttype) %(objectname)")
	if err != nil {
		return nil, err
	}
	var found []string
	for line := range strings.Lines(out) {
		if oid, ok := strings.CutPrefix(strings.TrimSpace(line), "commit "); ok {
			found = append(found, oid)
		}
	}
	return found, nil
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
