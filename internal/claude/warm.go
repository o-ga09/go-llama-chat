package claude

import (
	"context"
	"log/slog"
	"os"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

// spareKey は、まだ会話に割り当てていない作業環境の、作業場所の名前。
const spareKey = "spare"

// warmup は、次の発言に備えて先に起動している作業環境。
type warmup struct {
	key  string // 会話のIDか spareKey
	done chan struct{}
	l    *live // doneが閉じた後に読む。起動できなければnil
}

// Warm は、次の発言に備えて、裏で作業環境を起動しておく。
// sessionIDが空なら、まだ始まっていない会話のために用意する。resumeは続きを頼むClaude Codeの会話のID。
func (c *Client) Warm(ctx context.Context, sessionID, resume string, repository *session.CodeRepository) error {
	status, err := c.Status(ctx)
	if err != nil || !status.Ready() {
		return err
	}
	key := sessionID
	if key == "" {
		key = spareKey
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.warm != nil || c.lives[key] != nil || c.running[key] {
		return nil
	}
	w := &warmup{key: key, done: make(chan struct{})}
	c.warm = w
	go func() {
		defer close(w.done)
		dir, _, err := c.Workspaces.prepare(key, nil)
		if err != nil {
			slog.Warn("warm up", "error", err)
			return
		}
		if repository != nil {
			if err := c.checkout(context.Background(), key, *repository); err != nil {
				slog.Warn("warm up", "error", err)
				return
			}
		}
		l, err := c.start(dir, status.Settings)
		if err != nil {
			slog.Warn("warm up", "error", err)
			return
		}
		if err := l.ensureProcess(l.gate.ctx, l.args(status.Settings), processDir(repository), resume); err != nil {
			slog.Warn("warm up", "error", err)
		}
		w.l = l
		l.expire(func() { c.discardWarm(w) })
	}()
	return nil
}

// adopt は、先に起動していた作業環境があれば、この会話のものにする。
// 起動の途中なら、waiting を呼んでから終わるのを待つ。
func (c *Client) adopt(ctx context.Context, sessionID string, waiting func()) *live {
	fresh := !c.Workspaces.Exists(sessionID)
	c.mu.Lock()
	w := c.warm
	if w == nil || w.key != sessionID && (w.key != spareKey || !fresh) {
		c.mu.Unlock()
		return nil
	}
	c.warm = nil
	c.mu.Unlock()

	select {
	case <-w.done:
	default:
		waiting()
		select {
		case <-w.done:
		case <-ctx.Done():
			go c.discardWarm(w)
			return nil
		}
	}
	if w.l == nil {
		return nil
	}
	if w.key != sessionID {
		// VMは開いたフォルダーを見ているので、名前を変えても使い続けられる。
		if err := c.Workspaces.rename(w.key, sessionID); err != nil {
			slog.Warn("adopt workspace", "error", err)
			w.l.close()
			return nil
		}
	}
	w.l.stopTimer()
	return w.l
}

// discardWarm は、使われなかった作業環境を止める。
func (c *Client) discardWarm(w *warmup) {
	c.mu.Lock()
	if c.warm == w {
		c.warm = nil
	}
	c.mu.Unlock()
	<-w.done
	if w.l != nil {
		w.l.close()
	}
	if w.key == spareKey {
		if err := os.RemoveAll(c.Workspaces.Dir(spareKey)); err != nil {
			slog.Warn("remove spare workspace", "error", err)
		}
	}
}
