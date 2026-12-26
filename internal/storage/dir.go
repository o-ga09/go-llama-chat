package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sync"

	"github.com/o-ga09/go-llama-chat/internal/atomicfile"
)

// Dir はフォルダー（Vault）に保存する。排他制御はプロセス内に限る。
type Dir struct {
	root string
	mu   sync.Mutex
}

var _ Store = (*Dir)(nil)

// NewDir は保存先のルートを受け取る。中のフォルダーは、最初の保存時に作る。
func NewDir(root string) *Dir {
	return &Dir{root: root}
}

func (d *Dir) path(name string) string {
	return filepath.Join(d.root, filepath.FromSlash(name))
}

func (d *Dir) Read(_ context.Context, name string) ([]byte, error) {
	return os.ReadFile(d.path(name))
}

// Open も、Create と同じ理由でルートの外には出ない。
func (d *Dir) Open(_ context.Context, name string) (io.ReadSeekCloser, error) {
	root, err := os.OpenRoot(d.root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.Open(name)
}

func (d *Dir) Update(ctx context.Context, name string, fn func([]byte) ([]byte, error)) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	old, err := d.Read(ctx, name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	data, err := fn(old)
	if err != nil {
		return err
	}
	if err := d.mkdir(name); err != nil {
		return err
	}
	return atomicfile.Write(d.path(name), data)
}

func (d *Dir) Append(_ context.Context, name string, data []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.mkdir(name); err != nil {
		return err
	}
	f, err := os.OpenFile(d.path(name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	return errors.Join(err, f.Close())
}

func (d *Dir) mkdir(name string) error {
	if err := os.MkdirAll(filepath.Dir(d.path(name)), 0o700); err != nil {
		return fmt.Errorf("create folder: %w", err)
	}
	return nil
}

// Create は、名前に利用者やClaudeの付けたものを含みうるため、ルートの外には出ない。
func (d *Dir) Create(_ context.Context, name string, r io.Reader) error {
	root, err := os.OpenRoot(d.root)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := root.MkdirAll(path.Dir(name), 0o700); err != nil {
		return fmt.Errorf("create folder: %w", err)
	}
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if err := errors.Join(err, f.Close()); err != nil {
		return errors.Join(err, root.Remove(name))
	}
	return nil
}

func (d *Dir) Replace(_ context.Context, name string, r io.Reader) error {
	if err := d.mkdir(name); err != nil {
		return err
	}
	return atomicfile.WriteFrom(d.path(name), r)
}

func (d *Dir) Remove(_ context.Context, name string) error {
	if err := os.Remove(d.path(name)); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (d *Dir) Walk(_ context.Context, folder string) ([]Entry, error) {
	var entries []Entry
	err := fs.WalkDir(os.DirFS(d.root), path.Clean(folder), func(name string, e fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // フォルダーがないか、見ている間に消えた
		}
		if err != nil || e.IsDir() {
			return err
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		entries = append(entries, Entry{Name: name, UpdatedAt: info.ModTime()})
		return nil
	})
	return entries, err
}
