package claude

import (
	"context"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/storage"
)

// keepTimeout は、返答の後に、作業の結果を保存し終えるまで待つ時間。
const keepTimeout = 5 * time.Minute

// keepInterval は、作業中に途中の状態を保存する間隔。作業環境のCPUを使うため、あまり短くしない。
var keepInterval = 3 * time.Minute

// handOver は、終わるとディスクが消えるジョブのために、会話の続き・リポジトリ・作ったファイル・
// キャッシュを保存先に残し、前のジョブが残したものを使うようにする。
func (c *Client) handOver(data storage.Store) {
	c.transcripts = &transcripts{data: data, configDir: c.configDir}
	c.kept = newKeptRepositories(data)
	c.Workspaces.keep = true
	c.cache = newPackageCache(data, c.guestCacheDir())
	ctx, cancel := context.WithCancel(context.Background())
	c.background.Go(func() {
		defer cancel()
		c.cache.restore(ctx)
	})
	go func() {
		select {
		case <-c.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
}

func (c *Client) guestCacheDir() string { return filepath.Join(c.env.dir, "guest-cache") }

// finishHandOver は、作業環境をすべて止めた後に、キャッシュを残し、使わなくなったものを消す。
func (c *Client) finishHandOver() {
	if c.kept == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), keepTimeout)
	defer cancel()
	if err := c.cache.save(ctx); err != nil {
		slog.Error("save cache", "error", err)
	}
	if err := c.kept.clean(ctx, time.Now()); err != nil {
		slog.Warn("clean saved repositories", "error", err)
	}
	if err := c.Workspaces.clean(ctx, time.Now()); err != nil {
		slog.Warn("clean saved files", "error", err)
	}
}

// keepWork は、stopを呼ぶまで、作業の途中の状態を保存し続ける。stopは、最後の保存が終わるまで待つ。
func (c *Client) keepWork(sessionID string, l *live) (stop func()) {
	if c.kept == nil {
		return func() {}
	}
	stopped, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(keepInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				c.saveWork(sessionID, l, false)
			case <-stopped:
				return
			}
		}
	}()
	return sync.OnceFunc(func() {
		close(stopped)
		<-done
		c.saveWork(sessionID, l, true)
	})
}

func (c *Client) saveWork(sessionID string, l *live, final bool) {
	ctx, cancel := context.WithTimeout(context.Background(), keepTimeout)
	defer cancel()
	if err := c.Workspaces.save(ctx, sessionID); err != nil {
		slog.Error("keep work", "session", sessionID, "error", err)
	}
	if l.vm.repo == nil || final && l.broken { // 応答しなくなった作業環境では、何も動かせない
		return
	}
	defer c.repos.acquire(*l.vm.repo)()
	if err := c.kept.save(ctx, l.vm.script, *l.vm.repo, sessionID, l.tree, final); err != nil {
		slog.Error("keep work", "session", sessionID, "error", err)
	}
}
