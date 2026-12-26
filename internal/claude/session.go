package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	linux "github.com/goccy/go-linux"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

const (
	// idleTimeout は、最後の作業から作業環境を止めるまでの時間。
	idleTimeout = 15 * time.Minute
	// maxIdle は、次の発言に備えて起動したままにしておく会話の数。1つで1GBほどのメモリを使う。
	maxIdle        = 2
	maxEventBytes  = 32 << 20
	maxStderrBytes = 8 << 10
)

// interruptTimeout は、停止の指示に応じるのを待つ時間。過ぎたら作業環境ごと止める。
var interruptTimeout = 5 * time.Second

// live は、会話の間起動したままにしておく作業環境。
//
// VMを残すので、作業中に入れたソフトや裏で動かしたプログラムは、次の発言でも使える。
// Claude Codeも1つのプロセスのまま、続けて依頼を受ける。
type live struct {
	vm     *machine
	gate   *gate
	cancel context.CancelFunc
	proc   *process // 起動していなければnil
	broken bool     // 応答しなくなり、使い続けられない
	// 以下は Client.mu で守る。
	busy     bool
	lastUsed time.Time
	timer    *time.Timer
}

func (l *live) close() {
	l.cancel()
	if err := l.vm.Close(); err != nil {
		slog.Error("stop linux", "error", err)
	}
}

// acquire は会話の作業環境を占有する。まだなければnilを返し、呼び出し側が start で起動する。
func (c *Client) acquire(sessionID string) (*live, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running[sessionID] {
		return nil, ErrBusy
	}
	c.running[sessionID] = true
	l := c.lives[sessionID]
	if l != nil {
		l.busy = true
		l.timer.Stop()
	}
	return l, nil
}

func (c *Client) start(sessionID, workDir string, settings Settings) (*live, error) {
	ctx, cancel := context.WithCancel(context.Background())
	g := newGate(ctx, settings)
	g.dial = c.dial
	vm, err := c.startMachine(g, workDir)
	if err != nil {
		cancel()
		return nil, err
	}
	l := &live{vm: vm, gate: g, cancel: cancel, busy: true}
	l.timer = time.AfterFunc(idleTimeout, func() { c.discardIdle(sessionID, l) })
	l.timer.Stop()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		go l.close()
		return nil, ErrNotReady
	}
	c.lives[sessionID] = l
	return l, nil
}

// release は占有を終える。環境が使えなければ捨て、使えれば次の発言に備えて残す。
func (c *Client) release(sessionID string, l *live) {
	c.mu.Lock()
	delete(c.running, sessionID)
	var unused []*live
	switch {
	case l == nil:
	case l.broken || c.closed:
		delete(c.lives, sessionID)
		unused = append(unused, l)
	default:
		l.busy, l.lastUsed = false, time.Now()
		l.timer.Reset(idleTimeout)
		unused = c.evict(maxIdle)
	}
	c.mu.Unlock()
	for _, l := range unused {
		l.close()
	}
}

// evict は、作業していない環境のうち新しいものをkeep個だけ残し、残りを外して返す。muを持って呼ぶこと。
func (c *Client) evict(keep int) []*live {
	type idle struct {
		id string
		l  *live
	}
	var idles []idle
	for id, l := range c.lives {
		if !l.busy {
			idles = append(idles, idle{id, l})
		}
	}
	slices.SortFunc(idles, func(a, b idle) int { return b.l.lastUsed.Compare(a.l.lastUsed) })
	var unused []*live
	for _, i := range idles[min(keep, len(idles)):] {
		i.l.timer.Stop()
		delete(c.lives, i.id)
		unused = append(unused, i.l)
	}
	return unused
}

func (c *Client) discardIdle(sessionID string, l *live) {
	c.mu.Lock()
	idle := c.lives[sessionID] == l && !l.busy
	if idle {
		delete(c.lives, sessionID)
	}
	c.mu.Unlock()
	if idle {
		l.close()
	}
}

// closeIdle は、作業していない環境をすべて止める。ログインや設定を、次の作業から反映させる。
func (c *Client) closeIdle() {
	c.mu.Lock()
	unused := c.evict(0)
	c.mu.Unlock()
	for _, l := range unused {
		l.close()
	}
}

// process は、続けて依頼を受けるClaude Codeのプロセス。
type process struct {
	args      []string
	sessionID string // Claude Code側の会話のID
	cmd       *linux.Cmd
	stdin     io.WriteCloser
	lines     chan streamLine // 出力が終わると閉じる
	stderr    *tail
}

// ensureProcess は、同じ指定で動いているプロセスがあれば使い、なければ会話を引き継いで起動する。
func (l *live) ensureProcess(ctx context.Context, args []string, resume string) error {
	if l.proc != nil {
		if slices.Equal(l.proc.args, args) && (resume == "" || resume == l.proc.sessionID) {
			return nil
		}
		// モデルや確認の仕方が変わった。
		l.stopProcess()
	}
	full := args
	if resume != "" {
		full = append(slices.Clone(args), "--resume", resume)
	}
	cmd := l.vm.Command(l.vm.claude, full...)
	p := &process{args: args, sessionID: resume, cmd: cmd, lines: make(chan streamLine), stderr: &tail{limit: maxStderrBytes}}
	cmd.Stderr = p.stderr
	var err error
	if p.stdin, err = cmd.StdinPipe(); err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(l.gate.ctx); err != nil {
		return fmt.Errorf("start claude: %w", err)
	}
	go p.read(l.gate.ctx, stdout)
	l.proc = p
	return ctx.Err()
}

// read は、Claude Codeの出力を1行ずつ読む。
// https://code.claude.com/docs/en/headless
func (p *process) read(ctx context.Context, r io.Reader) {
	defer close(p.lines)
	scanner := bufio.NewScanner(r)
	scanner.Buffer(nil, maxEventBytes)
	for scanner.Scan() {
		var line streamLine
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			slog.Warn("skip unreadable claude output", "error", err)
			continue
		}
		select {
		case p.lines <- line:
		case <-ctx.Done():
			return
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		slog.Error("read claude output", "error", err)
	}
}

// stopProcess は入力を閉じて終わらせる。VMと、裏で動いているプログラムは残す。
func (l *live) stopProcess() {
	p := l.proc
	l.proc = nil
	_ = p.stdin.Close()
	for {
		select {
		case _, ok := <-p.lines:
			if !ok {
				_ = p.cmd.Wait()
				return
			}
		case <-time.After(interruptTimeout):
			_ = p.cmd.Signal(linux.SIGKILL)
			return
		}
	}
}

func (p *process) send(message any) error {
	data, err := json.Marshal(message)
	if err != nil {
		return err
	}
	_, err = p.stdin.Write(append(data, '\n'))
	return err
}

func userMessage(text string) any {
	return map[string]any{
		"type":    "user",
		"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": text}}},
	}
}

// turn は1回の依頼を送り、結果が出るまで経過を伝える。
// ctxが終わったら中断を指示し、プロセスは次の依頼のために残す。
func (l *live) turn(ctx context.Context, prompt string, emit func(Event)) (reply string, err error) {
	p := l.proc
	if err := p.send(userMessage(prompt)); err != nil {
		l.stopProcess()
		return "", fmt.Errorf("send to claude: %w: %s", err, p.stderr)
	}
	parse := &parser{emit: emit, steps: map[string]session.DelegationStep{}}
	canceled, deadline := ctx.Done(), (<-chan time.Time)(nil)
	for {
		select {
		case line, ok := <-p.lines:
			if !ok {
				l.proc = nil
				if err := ctx.Err(); err != nil {
					return "", err
				}
				return "", errors.Join(fmt.Errorf("claude ended without a result: %s", p.stderr), p.cmd.Wait())
			}
			if line.Type == "system" && line.Subtype == "init" {
				p.sessionID = line.SessionID
			}
			if ctx.Err() == nil {
				parse.handle(line)
			}
			if line.Type != "result" {
				continue
			}
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if line.IsError {
				l.stopProcess() // 認証切れなどから立ち直れるように、次は起動し直す
				return "", taskError(line)
			}
			return line.Result, nil
		case <-canceled:
			canceled, deadline = nil, time.After(interruptTimeout)
			// Agent SDKと同じ形の、中断の指示。
			_ = p.send(map[string]any{
				"type": "control_request", "request_id": "interrupt-" + strconv.FormatInt(time.Now().UnixNano(), 36),
				"request": map[string]any{"subtype": "interrupt"},
			})
		case <-deadline:
			l.broken = true
			return "", ctx.Err()
		}
	}
}

// workspaceNote は、前の作業の続きを頼むときに、環境の何が残っているかを伝える。
func workspaceNote(hasFiles bool) string {
	if hasFiles {
		return "（環境を起動し直しました。作業フォルダーのファイルは残っていますが、追加で入れたソフトは消えています）\n\n"
	}
	return "（環境を作り直しました。前に作ったファイルと、追加で入れたソフトは消えています）\n\n"
}

// tail は最後の数KBだけを残す。
type tail struct {
	limit int
	data  []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.data = append(t.data, p...)
	if over := len(t.data) - t.limit; over > 0 {
		t.data = t.data[over:]
	}
	return len(p), nil
}

func (t *tail) String() string { return strings.TrimSpace(string(t.data)) }
