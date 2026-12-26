package session

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
)

const chatsDir = "chats"

// idPattern は New が発行するIDの形式。外部入力のIDをパスに使う前の検証を兼ねる。
var idPattern = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{8}$`)

// VaultRepository はVault内の chats/ に、1セッションにつき2ファイルを保存する。
//
//   - <id>.json: 正本。読み込みは常にこちらから行う
//   - <id>.md:   Obsidianでの閲覧用。保存のたびにJSONから生成し直す
//
// 排他制御はプロセス内に限る。CLIとWeb UIから同じ会話へ同時に書き込むと、後の書き込みが優先される。
type VaultRepository struct {
	dir string
	mu  sync.Mutex
}

var _ Repository = (*VaultRepository)(nil)

// NewVaultRepository はVaultルートを受け取り、保存先ディレクトリを用意する。
func NewVaultRepository(vault string) (*VaultRepository, error) {
	dir := filepath.Join(vault, chatsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create chats directory: %w", err)
	}
	return &VaultRepository{dir: dir}, nil
}

func (r *VaultRepository) Create(_ context.Context, s *Session) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.save(s)
}

func (r *VaultRepository) Get(_ context.Context, id string) (*Session, error) {
	return r.load(id)
}

func (r *VaultRepository) List(_ context.Context) ([]Summary, error) {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	summaries := []Summary{}
	for _, e := range entries {
		id, isJSON := strings.CutSuffix(e.Name(), ".json")
		if !isJSON || !idPattern.MatchString(id) {
			continue
		}
		s, err := r.load(id)
		if err != nil {
			slog.Warn("skip unreadable session", "id", id, "error", err)
			continue
		}
		summaries = append(summaries, s.Summary)
	}
	slices.SortFunc(summaries, func(a, b Summary) int {
		return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), cmp.Compare(b.ID, a.ID))
	})
	return summaries, nil
}

func (r *VaultRepository) Update(_ context.Context, id string, fn func(*Session)) (*Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, err := r.load(id)
	if err != nil {
		return nil, err
	}
	fn(s)
	if err := r.save(s); err != nil {
		return nil, err
	}
	return s, nil
}

func (r *VaultRepository) load(id string) (*Session, error) {
	if !idPattern.MatchString(id) {
		return nil, ErrNotFound
	}
	data, err := os.ReadFile(filepath.Join(r.dir, id+".json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read session %s: %w", id, err)
	}
	var s Session
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("decode session %s: %w", id, err)
	}
	return &s, nil
}

func (r *VaultRepository) save(s *Session) error {
	var doc bytes.Buffer
	enc := json.NewEncoder(&doc)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(s); err != nil {
		return fmt.Errorf("encode session %s: %w", s.ID, err)
	}
	if err := r.writeFile(s.ID+".json", doc.Bytes()); err != nil {
		return err
	}
	return r.writeFile(s.ID+".md", renderMarkdown(s))
}

// writeFile は一時ファイルからのrenameで書き込み、CLIやObsidianに書きかけの内容を読ませない。
func (r *VaultRepository) writeFile(name string, data []byte) error {
	tmp, err := os.CreateTemp(r.dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // rename成功後は対象がなく何も起きない

	_, writeErr := tmp.Write(data)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := os.Rename(tmp.Name(), filepath.Join(r.dir, name)); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}
