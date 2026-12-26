package claude

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sync"

	"github.com/o-ga09/go-llama-chat/internal/storage"
)

const cacheStoreDir = ".go-llama-chat/cache"

// maxCacheBytes は、保存するキャッシュの合計の上限。戻すとメモリを使うため、際限なく増やさない。
var maxCacheBytes int64 = 2 << 30

// cacheDirs は、保存するキャッシュ。上限を超えるときは、先にあるものを優先する。machine.go の環境変数と合わせること。
var cacheDirs = []string{"go-mod", "go-build", "pnpm", "npm", "pip"}

// packageCache は、作業環境の /cache を、次のジョブに引き継ぐ。
//
// 保存するのは、作業環境を止めた後だけにする。使っている途中のものをまとめると、書きかけのパッケージが混ざる。
// 複数のジョブが保存したら、後のものを残す。なくしても、取得し直せばよいものしか入っていない。
type packageCache struct {
	data     storage.Store
	dir      string
	restored chan struct{}
	mu       sync.Mutex
	sums     map[string]string // 保存してあるものの folder.sum
}

func newPackageCache(data storage.Store, dir string) *packageCache {
	return &packageCache{data: data, dir: dir, restored: make(chan struct{}), sums: map[string]string{}}
}

func cacheName(dir string) string { return path.Join(cacheStoreDir, dir+".tar.gz") }

// restore は、保存したキャッシュを戻す。失敗しても、作業はできる。
func (p *packageCache) restore(ctx context.Context) {
	defer close(p.restored)
	if err := os.MkdirAll(p.dir, 0o700); err != nil {
		slog.Warn("restore cache", "error", err)
		return
	}
	var wg sync.WaitGroup
	for _, name := range cacheDirs {
		wg.Go(func() {
			target := filepath.Join(p.dir, name)
			if _, err := os.Stat(target); err == nil {
				return
			}
			if err := restoreFolder(ctx, p.data, cacheName(name), target); err != nil {
				slog.Warn("restore cache", "name", name, "error", err)
				return
			}
			if f, err := p.list(name); err == nil {
				p.mu.Lock()
				p.sums[name] = f.sum
				p.mu.Unlock()
			}
		})
	}
	wg.Wait()
}

// wait は、戻し終わるのを待つ。nilなら、手元に残っているものをそのまま使う。
func (p *packageCache) wait(ctx context.Context) error {
	if p == nil {
		return nil
	}
	select {
	case <-p.restored:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *packageCache) list(name string) (folder, error) {
	root, err := os.OpenRoot(filepath.Join(p.dir, name))
	if err != nil {
		return folder{}, err
	}
	defer func() { _ = root.Close() }()
	return listFolder(root, nil, 0)
}

// save は、変わったものを保存する。上限に収まらないものは、保存してあるものも消し、次のジョブで一から作らせる。
func (p *packageCache) save(ctx context.Context) error {
	left := maxCacheBytes
	var errs []error
	for _, name := range cacheDirs {
		f, err := p.list(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if f.size > left {
			slog.Warn("cache is too large to keep", "name", name, "bytes", f.size)
			errs = append(errs, p.data.Remove(ctx, cacheName(name)))
			continue
		}
		left -= f.size
		if len(f.files) == 0 || p.sums[name] == f.sum {
			continue
		}
		root, err := os.OpenRoot(filepath.Join(p.dir, name))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := errors.Join(saveFolder(ctx, p.data, cacheName(name), root, f), root.Close()); err != nil {
			errs = append(errs, err)
			continue
		}
		p.sums[name] = f.sum
	}
	return errors.Join(errs...)
}
