package profile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/o-ga09/go-llama-chat/internal/atomicfile"
)

// settingsDir はアプリの設定を置く場所。ノートではないため、Obsidianに表示されない隠しフォルダーにする。
const settingsDir = ".go-llama-chat"

// VaultRepository はVault内の .go-llama-chat/profile.json に保存する。
type VaultRepository struct {
	path string
	mu   sync.Mutex
}

var _ Repository = (*VaultRepository)(nil)

func NewVaultRepository(vault string) *VaultRepository {
	return &VaultRepository{path: filepath.Join(vault, settingsDir, "profile.json")}
}

func (r *VaultRepository) Get(_ context.Context) (Profile, error) {
	return r.load()
}

func (r *VaultRepository) Update(_ context.Context, fn func(*Profile)) (Profile, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, err := r.load()
	if err != nil {
		return Profile{}, err
	}
	fn(&p)
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return Profile{}, fmt.Errorf("encode profile: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(r.path), 0o700); err != nil {
		return Profile{}, fmt.Errorf("create settings directory: %w", err)
	}
	if err := atomicfile.Write(r.path, data); err != nil {
		return Profile{}, err
	}
	return p, nil
}

func (r *VaultRepository) load() (Profile, error) {
	data, err := os.ReadFile(r.path)
	if errors.Is(err, fs.ErrNotExist) {
		return Profile{}, nil
	}
	if err != nil {
		return Profile{}, fmt.Errorf("read profile: %w", err)
	}
	var p Profile
	if err := json.Unmarshal(data, &p); err != nil {
		return Profile{}, fmt.Errorf("decode profile: %w", err)
	}
	return p, nil
}
