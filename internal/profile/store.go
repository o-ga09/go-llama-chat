package profile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"

	"github.com/o-ga09/go-llama-chat/internal/storage"
)

// profileName を置くのは、アプリの設定のための場所。ノートではないため、Obsidianに表示されない隠しフォルダーにする。
const profileName = ".go-llama-chat/profile.json"

// StoreRepository は保存先の .go-llama-chat/profile.json に保存する。
type StoreRepository struct {
	store storage.Store
}

var _ Repository = (*StoreRepository)(nil)

func NewStoreRepository(store storage.Store) *StoreRepository {
	return &StoreRepository{store: store}
}

func (r *StoreRepository) Get(ctx context.Context) (Profile, error) {
	data, err := r.store.Read(ctx, profileName)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Profile{}, fmt.Errorf("read profile: %w", err)
	}
	return decode(data)
}

func (r *StoreRepository) Update(ctx context.Context, fn func(*Profile)) (Profile, error) {
	var updated Profile
	err := r.store.Update(ctx, profileName, func(old []byte) ([]byte, error) {
		p, err := decode(old)
		if err != nil {
			return nil, err
		}
		fn(&p)
		updated = p
		return json.MarshalIndent(p, "", "  ")
	})
	if err != nil {
		return Profile{}, fmt.Errorf("update profile: %w", err)
	}
	return updated, nil
}

// decode は、まだ保存していなければ（dataがnilなら）空のProfileを返す。
func decode(data []byte) (Profile, error) {
	var p Profile
	if data == nil {
		return p, nil
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return Profile{}, fmt.Errorf("decode profile: %w", err)
	}
	return p, nil
}
