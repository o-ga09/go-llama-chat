package claude

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"log/slog"
	"mime"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/o-ga09/go-llama-chat/internal/session"
	"github.com/o-ga09/go-llama-chat/internal/storage"
)

// ErrFileNotFound は、作業場所に指定したファイルがないことを表す。
var ErrFileNotFound = errors.New("workspace file not found")

const (
	// savedDir は、作ったファイルを保存するフォルダー。
	savedDir = "Claude"
	// storedDir は、ジョブが作ったファイルを、画面から見るために置いておくフォルダー。
	storedDir = ".go-llama-chat/files"
	// keptWorkDir は、次のジョブに引き継ぐ作業場所を置くフォルダー。
	keptWorkDir  = ".go-llama-chat/workspaces"
	maxFiles     = 100
	maxTitleSize = 60
)

var (
	sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
	// ignoredDirs は、道具が作る、利用者に見せる必要のないフォルダー。
	ignoredDirs = []string{"node_modules", "__pycache__", "venv", "vendor"}
)

// Workspaces は会話ごとの作業場所。アプリの一時フォルダーに置き、終了時に消す。
//
// 中のファイルはVMの中のプログラムが自由に作れる。シンボリックリンクでホストの別の場所を
// 読み書きさせられないよう、必ず os.Root を通して扱う。
type Workspaces struct {
	root string
	data storage.Store
	// keep は、作業場所を保存先に残し、次のジョブに引き継ぐこと。
	keep bool
	mu   sync.Mutex
	sums map[string]string // 会話ごとの、最後に保存した folder.sum
}

func newWorkspaces(data storage.Store) (*Workspaces, error) {
	root, err := os.MkdirTemp("", "go-llama-chat-")
	if err != nil {
		return nil, fmt.Errorf("create workspace: %w", err)
	}
	return &Workspaces{root: root, data: data, sums: map[string]string{}}, nil
}

func (w *Workspaces) close() error {
	return os.RemoveAll(w.root)
}

func (w *Workspaces) dir(sessionID string) (string, error) {
	if !sessionIDPattern.MatchString(sessionID) {
		return "", ErrFileNotFound
	}
	return filepath.Join(w.root, sessionID), nil
}

// Dir は、会話の作業場所のパスを返す。まだ作られていないこともある。
func (w *Workspaces) Dir(sessionID string) string {
	return filepath.Join(w.root, filepath.Base(sessionID))
}

func (w *Workspaces) open(sessionID string) (*os.Root, error) {
	dir, err := w.dir(sessionID)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrFileNotFound
	}
	return root, err
}

func (w *Workspaces) rename(from, to string) error {
	source, err := w.dir(from)
	if err != nil {
		return err
	}
	target, err := w.dir(to)
	if err != nil {
		return err
	}
	return os.Rename(source, target)
}

// Exists は、会話の作業場所が残っているかを返す。
func (w *Workspaces) Exists(sessionID string) bool {
	dir, err := w.dir(sessionID)
	if err != nil {
		return false
	}
	_, err = os.Stat(dir)
	return err == nil
}

func keptWorkName(sessionID string) string { return path.Join(keptWorkDir, sessionID+".tar.gz") }

// Restore は、前のジョブが残した作業場所を取り出す。手元にあるか、残していなければ何もしない。
//
// 失敗したら、作業を始めないこと。空の作業場所で上書きし、残してあったものを失ってしまう。
func (w *Workspaces) Restore(ctx context.Context, sessionID string) error {
	if !w.keep || sessionID == spareKey {
		return nil
	}
	dir, err := w.dir(sessionID)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.Exists(sessionID) {
		return nil
	}
	if err := restoreFolder(ctx, w.data, keptWorkName(sessionID), dir); err != nil {
		return fmt.Errorf("restore workspace: %w", err)
	}
	return nil
}

// save は、作業場所を残す。最初の1回は、変わっていなくても保存し、使った日時を新しくする。
func (w *Workspaces) save(ctx context.Context, sessionID string) error {
	if !w.keep {
		return nil
	}
	root, err := w.open(sessionID)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	w.mu.Lock()
	defer w.mu.Unlock()
	f, err := listFolder(root, remadeDirs, maxKeptFile)
	if err != nil {
		return fmt.Errorf("save workspace: %w", err)
	}
	if w.sums[sessionID] == f.sum {
		return nil
	}
	if f.size > maxKeptWork {
		return fmt.Errorf("save workspace: %d bytes is too large", f.size)
	}
	if len(f.skipped) > 0 {
		slog.Warn("some files are too large to keep", "session", sessionID, "count", len(f.skipped))
	}
	if err := saveFolder(ctx, w.data, keptWorkName(sessionID), root, f); err != nil {
		return fmt.Errorf("save workspace: %w", err)
	}
	w.sums[sessionID] = f.sum
	return nil
}

// clean は、長く使っていない会話の、作業場所と、画面から見るために写したファイルを消す。
func (w *Workspaces) clean(ctx context.Context, now time.Time) error {
	kept, err := w.data.Walk(ctx, keptWorkDir)
	if err != nil {
		return err
	}
	stored, err := w.data.Walk(ctx, storedDir)
	if err != nil {
		return err
	}
	usedAt := map[string]time.Time{}
	use := func(id string, at time.Time) {
		if at.After(usedAt[id]) {
			usedAt[id] = at
		}
	}
	storedID := func(e storage.Entry) string {
		id, _, _ := strings.Cut(strings.TrimPrefix(e.Name, storedDir+"/"), "/")
		return id
	}
	keptID := func(e storage.Entry) string { return strings.TrimSuffix(path.Base(e.Name), ".tar.gz") }
	for _, e := range kept {
		use(keptID(e), e.UpdatedAt)
	}
	for _, e := range stored {
		use(storedID(e), e.UpdatedAt)
	}
	var errs []error
	remove := func(id, name string) {
		if now.Sub(usedAt[id]) >= treeLifetime {
			errs = append(errs, w.data.Remove(ctx, name))
		}
	}
	for _, e := range stored {
		remove(storedID(e), e.Name)
	}
	for _, e := range kept { // 途中で失敗しても、次に見つけられるよう、後で消す
		remove(keptID(e), e.Name)
	}
	return errors.Join(errs...)
}

// Stored は、Store で写したファイルのうち、残っているものの場所を返す。
func (w *Workspaces) Stored(ctx context.Context, sessionID string) (map[string]bool, error) {
	if !sessionIDPattern.MatchString(sessionID) {
		return nil, ErrFileNotFound
	}
	entries, err := w.data.Walk(ctx, path.Join(storedDir, sessionID))
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, e := range entries {
		names[e.Name] = true
	}
	return names, nil
}

// Input は作業場所に渡すファイル。
type Input struct {
	Name string
	Open func() (io.ReadCloser, error)
}

// prepare は作業場所を用意して入力を置き、作業前のファイルの状態を返す。
func (w *Workspaces) prepare(sessionID string, inputs []Input) (dir string, before snapshot, err error) {
	dir, err = w.dir(sessionID)
	if err != nil {
		return "", nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, fmt.Errorf("create workspace: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = root.Close() }()
	for _, input := range inputs {
		if err := place(root, input); err != nil {
			return "", nil, fmt.Errorf("copy input: %w", err)
		}
	}
	before, err = takeSnapshot(root)
	return dir, before, err
}

func place(root *os.Root, input Input) (err error) {
	// 前の作業で置いたものや、Claudeが書き換えたものを上書きしない。
	name := safeFileName(input.Name)
	for candidate := range candidateNames(name) {
		if _, err := root.Lstat(candidate); err != nil {
			name = candidate
			break
		}
	}
	src, err := input.Open()
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	return errors.Join(err, dst.Close())
}

type fileState struct {
	modTime time.Time
	size    int64
}

type snapshot map[string]fileState

func takeSnapshot(root *os.Root) (snapshot, error) {
	files := snapshot{}
	err := fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name != "." && (strings.HasPrefix(d.Name(), ".") || d.IsDir() && slices.Contains(ignoredDirs, d.Name())) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() && name != "." {
			// リポジトリの変更は、ファイルではなくコミットとして見せる。
			if _, err := root.Lstat(path.Join(name, ".git")); err == nil {
				return fs.SkipDir
			}
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files[name] = fileState{info.ModTime(), info.Size()}
		return nil
	})
	return files, err
}

// changes は、作業前から増えたか変わったファイルを名前順に返す。
func (w *Workspaces) changes(sessionID string, before snapshot) ([]session.DelegationFile, error) {
	root, err := w.open(sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	after, err := takeSnapshot(root)
	if err != nil {
		return nil, fmt.Errorf("list workspace: %w", err)
	}
	var files []session.DelegationFile
	for name, state := range after {
		if old, ok := before[name]; !ok || !old.modTime.Equal(state.modTime) || old.size != state.size {
			files = append(files, session.DelegationFile{Path: name, Size: state.size})
		}
	}
	slices.SortFunc(files, func(a, b session.DelegationFile) int { return strings.Compare(a.Path, b.Path) })
	if len(files) > maxFiles {
		slog.Warn("too many files were created; showing only some", "session", sessionID, "count", len(files), "shown", maxFiles)
		files = files[:maxFiles]
	}
	return files, nil
}

// Open は作業場所のファイルを開く。
func (w *Workspaces) Open(sessionID, name string) (*os.File, error) {
	root, err := w.open(sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return openRegular(root, name)
}

// OpenFile は、作業で作られたファイルを、Store で写したものも含めて開く。
func (w *Workspaces) OpenFile(ctx context.Context, sessionID string, file session.DelegationFile) (io.ReadSeekCloser, error) {
	if file.StoredPath == "" {
		return w.Open(sessionID, file.Path)
	}
	content, err := w.data.Open(ctx, file.StoredPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrFileNotFound
	}
	return content, err
}

// Store は、作業場所のファイルを、別のマシンからも見られるように保存先へ写し、写した場所を返す。
// keyは、同じファイルを別の回の作業で写したものと分けるための名前。
func (w *Workspaces) Store(ctx context.Context, sessionID, key, name string) (string, error) {
	src, err := w.Open(sessionID, name)
	if err != nil {
		return "", err
	}
	defer func() { _ = src.Close() }()
	target := path.Join(storedDir, sessionID, key, name)
	if err := w.data.Create(ctx, target, src); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("store file: %w", err)
	}
	return target, nil
}

func openRegular(root *os.Root, name string) (*os.File, error) {
	if !fs.ValidPath(name) {
		return nil, ErrFileNotFound
	}
	// 名前付きパイプなどを開くと、読み込みが終わらなくなる。
	if info, err := root.Stat(name); err != nil || !info.Mode().IsRegular() {
		return nil, ErrFileNotFound
	}
	return root.Open(name)
}

// Save はファイルを保存先の Claude/<会話の題名>/ に写し、保存先の中でのパスを返す。
// 同じ名前のファイルがあれば、番号を付けて残す。
func (w *Workspaces) Save(ctx context.Context, sessionID, title string, file session.DelegationFile) (string, error) {
	name := file.Path
	src, err := w.OpenFile(ctx, sessionID, file)
	if err != nil {
		return "", err
	}
	defer func() { _ = src.Close() }()

	for target := range candidateNames(path.Join(savedDir, safeTitle(title), name)) {
		err := w.data.Create(ctx, target, src)
		if err == nil {
			return target, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("save file: %w", err)
		}
		if _, err := src.Seek(0, io.SeekStart); err != nil {
			return "", err
		}
	}
	return "", fs.ErrExist // candidateNames は終わらないため、ここには来ない
}

// candidateNames は、元の名前に続けて、「名前 2.拡張子」のように番号を付けた名前を順に返す。
func candidateNames(name string) iter.Seq[string] {
	return func(yield func(string) bool) {
		ext := path.Ext(name)
		base := strings.TrimSuffix(name, ext)
		for i, candidate := 2, name; yield(candidate); i++ {
			candidate = fmt.Sprintf("%s %d%s", base, i, ext)
		}
	}
}

// safeFileName は、利用者が付けた名前を1つのファイル名として使える形にする。
func safeFileName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || unicode.IsControl(r) {
			return '_'
		}
		return r
	}, name)
	if name = strings.TrimLeft(name, "."); name == "" {
		return "file"
	}
	return name
}

// safeTitle は、会話の題名をObsidianのリンクでも使えるフォルダー名にする。
func safeTitle(title string) string {
	title = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`/\:*?"<>|#^[]`, r) || unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.TrimSuffix(title, "…"))
	if runes := []rune(title); len(runes) > maxTitleSize {
		title = string(runes[:maxTitleSize])
	}
	if title = strings.Trim(title, " ."); title == "" {
		return "会話"
	}
	return title
}

// MediaType はファイル名から種類を推測する。
func MediaType(name string) string {
	if t := mime.TypeByExtension(strings.ToLower(path.Ext(name))); t != "" {
		return t
	}
	return "application/octet-stream"
}
