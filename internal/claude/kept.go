package claude

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/session"
	"github.com/o-ga09/go-llama-chat/internal/storage"
)

const (
	keptDir       = ".go-llama-chat/repositories"
	keptStateName = "state.json"
	keptPacksDir  = "saved" // inboxの中の、保存してあったpackの置き場所
	// maxKeptPacks を超えたら、次の保存で1つにまとめ直す。
	maxKeptPacks = 20
	// packGrace は、使われていないpackを消すまでの時間。保存の途中のものを消さないようにする。
	packGrace = 24 * time.Hour
)

var (
	oidPattern = regexp.MustCompile(`^[0-9a-f]{40,64}$`)
	refPattern = regexp.MustCompile(`^refs/(heads|tags)/[^\s[:cntrl:]]+$`)
)

// keptRepositories は、リポジトリでの作業を保存先に残し、ディスクの消えた後のジョブに引き継ぐ。
//
//	<所有者>/<名前>/
//	  state.json     ブランチと、会話ごとの作業フォルダーの状態
//	  packs/<ID>.pack  GitHubにないコミット。書き換えず、増えた分を足していく
//
// VMに触れさせた複製は、ホストのgitで開かない（repositories を参照）。packの作成と読み込みはVMの中で行い、
// ホストは中身を見ずに受け渡す。nilなら何もしない。手元のディスクには、そのまま残るため。
type keptRepositories struct {
	data  storage.Store
	repos map[string]*keptRepository // 複製のフォルダーごと。repositories.acquire で守る
}

// keptState は、保存先にある、1つのリポジトリの状態。
type keptState struct {
	Packs []string `json:"packs"`
	// Refs は、ブランチとタグ。
	Refs  map[string]string   `json:"refs"`
	Trees map[string]keptTree `json:"trees"` // 会話のIDごと
	// Pins は、packに含めていない、GitHubから取得したコミットのうち、packの中身が必要とするもの。
	// GitHubでブランチが消えても、なくさないようにする。
	Pins []string `json:"pins"`
}

// keptTree は、会話の作業フォルダーの状態。どの項目もコミットで、コミットしていない変更もコミットの形にして残す。
type keptTree struct {
	Base   string `json:"base"`
	Head   string `json:"head"`
	Branch string `json:"branch,omitempty"`
	Staged string `json:"staged"`
	Work   string `json:"work"`
	// Dirty は、消すと失われる変更があること。
	Dirty  bool      `json:"dirty"`
	UsedAt time.Time `json:"usedAt"`
}

func (t keptTree) same(other keptTree) bool {
	t.UsedAt = other.UsedAt
	return t == other
}

func (s keptState) oids() map[string]bool {
	oids := map[string]bool{}
	for _, oid := range s.Refs {
		oids[oid] = true
	}
	for _, t := range s.Trees {
		for _, oid := range []string{t.Base, t.Head, t.Staged, t.Work} {
			oids[oid] = true
		}
	}
	return oids
}

// keptRepository は、保存先の状態のうち、このジョブの複製に反映したもの。
type keptRepository struct {
	folder string
	last   keptState           // 最後に見た、保存先の状態
	packs  map[string]bool     // 複製に取り込んだpack
	have   map[string]bool     // 複製にも保存先にもあるコミット
	refs   map[string]string   // 最後に合わせたときの、複製のブランチとタグ
	trees  map[string]keptTree // 最後に合わせたときの作業フォルダー
}

// guestExec は、VMの中でシェルスクリプトを動かし、標準出力を返す。
type guestExec func(ctx context.Context, input, script string, args ...string) (string, error)

func (m *machine) script(ctx context.Context, input, script string, args ...string) (string, error) {
	cmd := m.Command("sh", append([]string{"-c", script, "sh"}, args...)...)
	stdout, stderr := &strings.Builder{}, &tail{limit: maxStderrBytes}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(input), stdout, stderr
	if err := cmd.Run(ctx); err != nil {
		return "", fmt.Errorf("%w: %s", err, stderr)
	}
	return stdout.String(), nil
}

func newKeptRepositories(data storage.Store) *keptRepositories {
	return &keptRepositories{data: data, repos: map[string]*keptRepository{}}
}

func readKeptState(ctx context.Context, data storage.Store, folder string) (keptState, error) {
	raw, err := data.Read(ctx, path.Join(folder, keptStateName))
	if errors.Is(err, fs.ErrNotExist) {
		return decodeKeptState(nil)
	}
	if err != nil {
		return keptState{}, err
	}
	return decodeKeptState(raw)
}

func decodeKeptState(raw []byte) (keptState, error) {
	var state keptState
	if raw != nil {
		if err := json.Unmarshal(raw, &state); err != nil {
			return keptState{}, fmt.Errorf("decode saved repository: %w", err)
		}
	}
	if state.Refs == nil {
		state.Refs = map[string]string{}
	}
	if state.Trees == nil {
		state.Trees = map[string]keptTree{}
	}
	return state, nil
}

// open は、保存先の状態を読み、まだ取り込んでいないpackをVMに見せる場所に置く。acquire してから呼ぶこと。
func (k *keptRepositories) open(ctx context.Context, s shared, r session.CodeRepository) (*keptRepository, error) {
	if k == nil || r.GitHub == "" {
		return nil, nil
	}
	repo := k.repos[s.dir]
	if repo == nil {
		repo = &keptRepository{
			folder: path.Join(keptDir, r.GitHub),
			packs:  map[string]bool{}, have: map[string]bool{}, refs: map[string]string{}, trees: map[string]keptTree{},
		}
		k.repos[s.dir] = repo
	}
	for attempt := 1; ; attempt++ {
		state, err := readKeptState(ctx, k.data, repo.folder)
		if err != nil {
			return nil, err
		}
		err = k.download(ctx, s, repo, state.Packs)
		if err == nil {
			repo.last = state
			return repo, nil
		}
		// 読んだ後に、ほかのジョブがpackをまとめ直したかもしれない。
		if !errors.Is(err, fs.ErrNotExist) || attempt == 3 {
			return nil, fmt.Errorf("restore repository: %w", err)
		}
	}
}

func (k *keptRepositories) download(ctx context.Context, s shared, repo *keptRepository, packs []string) error {
	dir := filepath.Join(s.inboxDir(), keptPacksDir)
	if err := errors.Join(os.RemoveAll(dir), os.MkdirAll(dir, 0o700)); err != nil {
		return err
	}
	for i, name := range packs {
		if repo.packs[name] {
			continue
		}
		if err := k.downloadPack(ctx, path.Join(repo.folder, "packs", name), filepath.Join(dir, strconv.Itoa(i)+".pack")); err != nil {
			return err
		}
	}
	return nil
}

func (k *keptRepositories) downloadPack(ctx context.Context, name, target string) error {
	src, err := k.data.Open(ctx, name)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := os.Create(target)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	return errors.Join(err, dst.Close())
}

// pins は、GitHubから消えていても残しておくコミット。
func (repo *keptRepository) pins() []string {
	if repo == nil {
		return nil
	}
	oids := repo.last.oids()
	for _, oid := range repo.last.Pins {
		oids[oid] = true
	}
	return slices.Sorted(maps.Keys(oids))
}

// restoreScript は、保存してあったコミットを取り込み、まだないブランチを作る。
// 作業フォルダーの状態も渡されていれば、コミットしていない変更を含めて元に戻す。
const restoreScript = `set -e
cd ` + guestRepoDir + `/` + gitDir + `
for pack in ` + guestInboxDir + `/` + keptPacksDir + `/*.pack; do
  [ ! -e "$pack" ] || git index-pack --stdin < "$pack" > /dev/null
done
while read -r oid ref; do
  git show-ref --verify --quiet "$ref" || { git update-ref "$ref" "$oid"; echo "$ref"; }
done
[ -n "$3" ] || exit 0
git update-ref "refs/go-llama-chat/base/$2" "$3"
cd "$1"
git read-tree --reset -u "$7"
if [ -n "$5" ] && [ "$(git rev-parse --verify --quiet "$5")" = "$4" ]; then
  git symbolic-ref HEAD "$5"
else
  git update-ref --no-deref HEAD "$4"
fi
git read-tree --reset "$6"
git update-index -q --refresh > /dev/null || true`

// restore は、attach の後に、保存してあったものを複製と作業フォルダーに反映する。
func (repo *keptRepository) restore(ctx context.Context, run guestExec, s shared, sessionID, tree string) error {
	if repo == nil {
		return nil
	}
	var refs strings.Builder
	for _, ref := range slices.Sorted(maps.Keys(repo.last.Refs)) {
		if _, ok := repo.refs[ref]; !ok {
			fmt.Fprintf(&refs, "%s %s\n", repo.last.Refs[ref], ref)
		}
	}
	saved, exists := repo.last.Trees[sessionID]
	if _, ok := repo.trees[sessionID]; ok || !exists {
		saved = keptTree{} // このジョブで使っている途中か、初めて使う
	}
	out, err := run(ctx, refs.String(), restoreScript, s.tree(tree), tree, saved.Base, saved.Head, saved.Branch, saved.Staged, saved.Work)
	if err != nil {
		return fmt.Errorf("restore repository: %w", err)
	}
	for ref := range strings.Lines(out) {
		ref = strings.TrimSpace(ref)
		if oid, ok := repo.last.Refs[ref]; ok {
			repo.refs[ref] = oid
		}
	}
	for _, name := range repo.last.Packs {
		repo.packs[name] = true
	}
	maps.Copy(repo.have, repo.last.oids())
	if saved.Work != "" {
		repo.trees[sessionID] = saved
	}
	return nil
}

// keepScript は、作業フォルダーの状態をコミットの形にし、まだ保存していないコミットを1つのpackにまとめる。
//
// Claudeが作業している間にも動かすため、作業フォルダーのインデックスには触れず、写しを使う。
// 日時を固定し、中身が同じなら同じコミットになるようにする。
const keepScript = `set -e
cd "$1"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cat > "$tmp/input"
export GIT_AUTHOR_NAME=go-llama-chat GIT_AUTHOR_EMAIL=go-llama-chat@localhost GIT_AUTHOR_DATE='946684800 +0000'
export GIT_COMMITTER_NAME=go-llama-chat GIT_COMMITTER_EMAIL=go-llama-chat@localhost GIT_COMMITTER_DATE='946684800 +0000'
existing() { git cat-file --batch-check='%(objectname)' | grep -v ' missing$' || true; }

head=$(git rev-parse --verify HEAD)
base=$(git rev-parse --verify "refs/go-llama-chat/base/$2")
branch=$(git symbolic-ref --quiet HEAD || true)
cp "$(git rev-parse --absolute-git-dir)/index" "$tmp/index"
export GIT_INDEX_FILE="$tmp/index"
staged=$(git write-tree 2> /dev/null) || staged=$(git rev-parse 'HEAD^{tree}')
{
  echo .
  find . -name .git -prune -o -name node_modules -prune -o -type f -size +"$4"k -print | sed 's|^\./|:(exclude,top,literal)|'
} > "$tmp/paths"
git -c advice.addEmbeddedRepo=false add -A --pathspec-from-file="$tmp/paths"
work=$(git write-tree)
unset GIT_INDEX_FILE
echo "dirty $([ "$staged $work" = "$(git rev-parse 'HEAD^{tree}') $(git rev-parse 'HEAD^{tree}')" ] && echo no || echo yes)"
staged=$(git commit-tree "$staged" -p "$head" -m staged)
work=$(git commit-tree "$work" -p "$head" -m work)
echo "base $base"
echo "head $head"
echo "branch $branch"
echo "staged $staged"
echo "work $work"
git for-each-ref --format='%(objectname) %(refname)' refs/heads refs/tags > "$tmp/refs"
sed 's/^/ref /' "$tmp/refs"

{ echo "$head"; echo "$base"; echo "$staged"; echo "$work"; cut -d' ' -f1 "$tmp/refs"; sed -n 's/^want //p' "$tmp/input"; } | sort -u | existing > "$tmp/tips"
sed 's/^/tip /' "$tmp/tips"
sed -n 's/^known //p' "$tmp/input" | existing | sed 's/^/^/' > "$tmp/known"
sed -n 's/^have //p' "$tmp/input" | existing | sed 's/^/^/' > "$tmp/have"
cat "$tmp/tips" "$tmp/known" | git rev-list --boundary --stdin | sed -n 's/^-/pin /p'
cat "$tmp/tips" "$tmp/known" "$tmp/have" > "$tmp/revisions"
rm -f "$3"
if [ -n "$(git rev-list --objects --stdin < "$tmp/revisions" | head -n 1)" ]; then
  mkdir -p "$(dirname "$3")"
  git pack-objects --quiet --revs --stdout --delta-base-offset < "$tmp/revisions" > "$3"
fi`

// guestWork は、keepScript の結果。
type guestWork struct {
	tree keptTree
	refs map[string]string
	tips map[string]bool
	pins []string
}

func parseGuestWork(out string) (guestWork, error) {
	w := guestWork{refs: map[string]string{}, tips: map[string]bool{}}
	for line := range strings.Lines(out) {
		kind, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		switch kind {
		case "dirty":
			w.tree.Dirty = value != "no"
			continue
		case "branch":
			if value != "" && !refPattern.MatchString(value) {
				return w, fmt.Errorf("unexpected branch %q", value)
			}
			w.tree.Branch = value
			continue
		}
		oid, ref, _ := strings.Cut(value, " ")
		if !oidPattern.MatchString(oid) {
			return w, fmt.Errorf("unexpected line %q", line)
		}
		switch kind {
		case "base":
			w.tree.Base = oid
		case "head":
			w.tree.Head = oid
		case "staged":
			w.tree.Staged = oid
		case "work":
			w.tree.Work = oid
		case "tip":
			w.tips[oid] = true
		case "pin":
			w.pins = append(w.pins, oid)
		case "ref":
			if !refPattern.MatchString(ref) {
				return w, fmt.Errorf("unexpected ref %q", ref)
			}
			w.refs[ref] = oid
		}
	}
	if w.tree.Base == "" || w.tree.Head == "" || w.tree.Staged == "" || w.tree.Work == "" {
		return w, errors.New("the state of the worktree is missing")
	}
	if w.tree.Branch == "" && w.tree.Head != w.tree.Base {
		w.tree.Dirty = true // ブランチにないコミットがある
	}
	return w, nil
}

// save は、作業フォルダーとブランチの状態を保存する。変わっていなければ、finalのときに使った日時だけを記録する。
// acquire してから呼ぶこと。
func (k *keptRepositories) save(ctx context.Context, run guestExec, s shared, sessionID, tree string, final bool) error {
	if k == nil || k.repos[s.dir] == nil {
		return nil
	}
	repo := k.repos[s.dir]
	known := s.state().Refs
	full := len(repo.last.Packs) >= maxKeptPacks
	var input strings.Builder
	for oid := range mapsValues(known) {
		fmt.Fprintf(&input, "known %s\n", oid)
	}
	lastOIDs := repo.last.oids()
	for oid := range repo.have {
		if !full {
			fmt.Fprintf(&input, "have %s\n", oid)
		}
		if lastOIDs[oid] {
			fmt.Fprintf(&input, "want %s\n", oid)
		}
	}
	packFile := sessionID + ".pack"
	out, err := run(ctx, input.String(), keepScript, s.tree(tree), tree, guestRepoDir+"/"+outDir+"/"+packFile, strconv.Itoa(maxKeptFile>>10))
	if err != nil {
		return fmt.Errorf("save repository: %w", err)
	}
	work, err := parseGuestWork(out)
	if err != nil {
		return fmt.Errorf("save repository: %w", err)
	}
	maps.DeleteFunc(work.refs, func(ref, oid string) bool { return known[ref] == oid }) // GitHubにあるタグ
	work.tree.UsedAt = time.Now()
	if !final && work.tree.same(repo.trees[sessionID]) && maps.Equal(work.refs, repo.refs) {
		return nil
	}
	pack, err := k.upload(ctx, s, repo.folder, packFile)
	if err != nil {
		return fmt.Errorf("save repository: %w", err)
	}
	var next keptState
	var unused []string
	err = k.data.Update(ctx, path.Join(repo.folder, keptStateName), func(old []byte) ([]byte, error) {
		current, err := decodeKeptState(old)
		if err != nil {
			return nil, err
		}
		next, unused = repo.merge(current, work, sessionID, pack, full)
		return json.Marshal(next)
	})
	if err != nil {
		return fmt.Errorf("save repository: %w", err)
	}
	for _, name := range unused {
		if err := k.data.Remove(ctx, path.Join(repo.folder, "packs", name)); err != nil {
			slog.Warn("remove old pack", "error", err)
		}
	}
	repo.last, repo.refs, repo.trees[sessionID] = next, work.refs, work.tree
	maps.Copy(repo.have, work.tips)
	if pack != "" {
		repo.packs[pack] = true
	}
	return nil
}

// upload は、VMの中で作ったpackを保存し、その名前を返す。なければ空を返す。
func (k *keptRepositories) upload(ctx context.Context, s shared, folder, file string) (string, error) {
	root, err := os.OpenRoot(s.sharedDir())
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	f, err := openRegular(root, outDir+"/"+file)
	if errors.Is(err, ErrFileNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	name := rand.Text() + ".pack"
	if err := k.data.Create(ctx, path.Join(folder, "packs", name), f); err != nil {
		return "", err
	}
	return name, root.Remove(outDir + "/" + file)
}

// merge は、このジョブの変更を、保存先の状態に重ねる。unusedは、要らなくなったpack。
//
// 最後に合わせた後に、ほかのジョブも同じものを変えていたら、どちらも残す。
func (repo *keptRepository) merge(current keptState, work guestWork, sessionID, pack string, full bool) (next keptState, unused []string) {
	next = keptState{Packs: slices.Clone(current.Packs), Refs: maps.Clone(current.Refs), Trees: maps.Clone(current.Trees)}
	tree := work.tree
	for ref, oid := range work.refs {
		before, theirs := repo.refs[ref], current.Refs[ref]
		if oid == before || oid == theirs {
			continue
		}
		if theirs != "" && theirs != before {
			ref += "-" + sessionID
		}
		next.Refs[ref] = oid
	}
	if renamed := tree.Branch + "-" + sessionID; next.Refs[tree.Branch] != tree.Head && next.Refs[renamed] == tree.Head {
		tree.Branch = renamed
	}
	for ref, before := range repo.refs {
		if _, ok := work.refs[ref]; !ok && current.Refs[ref] == before {
			delete(next.Refs, ref)
		}
	}
	if theirs, ok := current.Trees[sessionID]; ok && theirs.Dirty && !theirs.same(repo.trees[sessionID]) && !theirs.same(tree) {
		next.Refs["refs/heads/recovered/"+sessionID+"-"+theirs.Work[:12]] = theirs.Work
	}
	next.Trees[sessionID] = tree

	covered := !slices.ContainsFunc(current.Packs, func(name string) bool { return !repo.packs[name] })
	for oid := range current.oids() {
		covered = covered && work.tips[oid]
	}
	pins := map[string]bool{}
	for _, oid := range work.pins {
		pins[oid] = true
	}
	if !covered {
		for _, oid := range current.Pins {
			pins[oid] = true
		}
	}
	next.Pins = slices.Sorted(maps.Keys(pins))
	if full && covered {
		next.Packs, unused = nil, current.Packs
	}
	if pack != "" {
		next.Packs = append(next.Packs, pack)
	}
	return next, unused
}

// clean は、長く使っていない作業フォルダーのうち失われる変更のないものと、使われていないpackを消す。
func (k *keptRepositories) clean(ctx context.Context, now time.Time) error {
	entries, err := k.data.Walk(ctx, keptDir)
	if err != nil {
		return err
	}
	var errs []error
	used := map[string]bool{}
	read := map[string]bool{}
	for _, e := range entries {
		if path.Base(e.Name) != keptStateName {
			continue
		}
		folder := path.Dir(e.Name)
		state, err := readKeptState(ctx, k.data, folder)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		old := func(_ string, t keptTree) bool { return !t.Dirty && now.Sub(t.UsedAt) >= treeLifetime }
		trees := maps.Clone(state.Trees)
		if maps.DeleteFunc(trees, old); len(trees) < len(state.Trees) {
			err := k.data.Update(ctx, e.Name, func(raw []byte) ([]byte, error) {
				state, err = decodeKeptState(raw)
				if err != nil {
					return nil, err
				}
				maps.DeleteFunc(state.Trees, old)
				return json.Marshal(state)
			})
			if err != nil {
				errs = append(errs, err)
				continue
			}
		}
		read[folder] = true
		for _, name := range state.Packs {
			used[path.Join(folder, "packs", name)] = true
		}
	}
	for _, e := range entries {
		// 状態を読めなかったリポジトリのものは、消さない。
		if path.Ext(e.Name) == ".pack" && read[path.Dir(path.Dir(e.Name))] && !used[e.Name] && now.Sub(e.UpdatedAt) >= packGrace {
			errs = append(errs, k.data.Remove(ctx, e.Name))
		}
	}
	return errors.Join(errs...)
}
