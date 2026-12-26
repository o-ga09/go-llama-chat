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
	"sync"
	"time"

	linux "github.com/goccy/go-linux"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

const (
	// DefaultIdleTimeout は、最後の作業から作業環境を止めるまでの時間。
	DefaultIdleTimeout = 15 * time.Minute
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
	tree   string   // リポジトリの作業フォルダーの名前
	// 以下は Client.mu で守る。
	busy     bool
	lastUsed time.Time
	timer    *time.Timer
}

func (l *live) close() {
	l.stopTimer()
	l.gate.gateway.close()
	l.cancel()
	if err := l.vm.Close(); err != nil {
		slog.Error("stop linux", "error", err)
	}
}

// expire は、使われないまま時間が過ぎたら fn を呼ぶ。
func (l *live) expire(timeout time.Duration, fn func()) {
	l.stopTimer()
	l.timer = time.AfterFunc(timeout, fn)
}

func (l *live) stopTimer() {
	if l.timer != nil {
		l.timer.Stop()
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
		l.stopTimer()
	}
	return l, nil
}

// start は作業環境を起動する。会話に割り当てるには assign を呼ぶ。
// repositoryがあれば、会話をまたいで使う複製から、treeKeyの作業フォルダーを用意する。
// 前のジョブが保存した、sessionIDの会話の変更があれば、元に戻す。
func (c *Client) start(ctx context.Context, sessionID, workDir, treeKey string, repository *session.CodeRepository, settings Settings) (*live, error) {
	if repository == nil {
		return c.launch(guest{workDir: workDir}, settings)
	}
	if err := c.ValidateRepository(*repository); err != nil {
		return nil, err
	}
	repo := c.repos.open(*repository)
	defer c.repos.acquire(repo)()
	kept, err := c.kept.open(ctx, repo, *repository)
	if err != nil {
		return nil, err
	}
	source, mirror, err := c.repositorySource(ctx, *repository, kept.pins())
	if err != nil {
		return nil, err
	}
	state, err := repo.prepare(ctx, source, mirror, treeKey, kept.pins())
	if err != nil {
		return nil, err
	}
	l, err := c.launch(guest{workDir: workDir, repo: &repo}, settings)
	if err != nil {
		return nil, err
	}
	l.tree = treeKey
	state.Trees[treeKey] = treeState{UsedAt: time.Now(), Dirty: state.Trees[treeKey].Dirty}
	err = errors.Join(repo.attach(ctx, l.vm, treeKey), repo.saveState(state))
	if err == nil {
		err = kept.restore(ctx, l.vm.script, repo, sessionID, treeKey)
	}
	if err != nil {
		l.close()
		return nil, err
	}
	return l, nil
}

func (c *Client) launch(guest guest, settings Settings) (*live, error) {
	if err := c.cache.wait(context.Background()); err != nil {
		return nil, err
	}
	c.syncUserSettings()
	ctx, cancel := context.WithCancel(context.Background())
	g := newGate(ctx, settings)
	g.dial, g.trusted, g.github = c.dial, pluginHosts(c.configDir), c.github
	g.gateway = newGateway(ctx, g, readMCPServers(c.mcpConfig))
	vm, err := c.startMachine(g, guest)
	if err != nil {
		g.gateway.close()
		cancel()
		return nil, err
	}
	return &live{vm: vm, gate: g, cancel: cancel}, nil
}

// assign は、作業環境を会話のものにする。
func (c *Client) assign(sessionID string, l *live) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		go l.close()
		return ErrNotReady
	}
	l.busy = true
	c.lives[sessionID] = l
	return nil
}

// release は占有を終える。環境が使えなければ捨て、使えれば次の発言に備えて残す。
func (c *Client) release(sessionID string, l *live) {
	c.saveLogin()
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
		l.expire(c.idleTimeout, func() { c.discardIdle(sessionID, l) })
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
	unused, w := c.evict(0), c.warm
	c.mu.Unlock()
	for _, l := range unused {
		l.close()
	}
	if w != nil {
		c.discardWarm(w)
	}
}

// process は、続けて依頼を受けるClaude Codeのプロセス。
type process struct {
	args      []string
	dir       string
	sessionID string // Claude Code側の会話のID
	cmd       *linux.Cmd
	stdin     io.WriteCloser
	lines     chan streamLine // 出力が終わると閉じる
	stderr    *tail
}

// ensureProcess は、同じ指定で動いているプロセスがあれば使い、なければ会話を引き継いで起動する。
// 起動したら、使えるコマンドを確かめて onCommands に渡す。
func (l *live) ensureProcess(ctx context.Context, args []string, dir, resume string, onCommands func([]reportedCommand)) error {
	if l.proc != nil {
		if slices.Equal(l.proc.args, args) && l.proc.dir == dir && (resume == "" || resume == l.proc.sessionID) {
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
	p := &process{args: args, dir: dir, sessionID: resume, cmd: cmd, lines: make(chan streamLine), stderr: &tail{limit: maxStderrBytes}}
	cmd.Stderr, cmd.Dir = p.stderr, dir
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
	go p.read(l.gate.ctx, stdout, onCommands)
	l.proc = p
	// Agent SDKと同じ形の、最初のやり取り。返事に、使えるコマンドの一覧が入る。
	if err := p.send(controlRequest("initialize", "initialize")); err != nil {
		slog.Warn("ask claude for commands", "error", err) // 終了していれば、依頼を送るときに分かる
	}
	return ctx.Err()
}

// read は、Claude Codeの出力を1行ずつ読む。
// https://code.claude.com/docs/en/headless
func (p *process) read(ctx context.Context, r io.Reader, onCommands func([]reportedCommand)) {
	defer close(p.lines)
	scanner := bufio.NewScanner(r)
	scanner.Buffer(nil, maxEventBytes)
	for scanner.Scan() {
		var line streamLine
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			slog.Warn("skip unreadable claude output", "error", err)
			continue
		}
		if line.Type == "control_response" {
			// 先に起動しただけのときは、次の依頼までlinesを誰も読まないので、ここで受け取る。
			if commands := line.Response.Response.Commands; commands != nil {
				onCommands(commands)
			}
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

// contextMessage は、返答を求めずに、次の依頼の前提を伝える発言。
func contextMessage(text string) any {
	message := userMessage(text)
	message["shouldQuery"] = false
	return message
}

func controlRequest(id, subtype string) any {
	return map[string]any{"type": "control_request", "request_id": id, "request": map[string]any{"subtype": subtype}}
}

func userMessage(text string) map[string]any {
	return map[string]any{
		"type":    "user",
		"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": text}}},
	}
}

// turn は1回の依頼を送り、結果が出るまで経過を伝える。prefaceがあれば、先に伝えておく。
// ctxが終わったら中断を指示し、プロセスは次の依頼のために残す。
func (l *live) turn(ctx context.Context, preface, prompt string, emit func(Event)) (reply string, err error) {
	p := l.proc
	first := any(userMessage(prompt))
	if preface != "" {
		first = contextMessage(preface)
	}
	if err := p.send(first); err != nil {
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
				waitErr := p.cmd.Wait() // 終わるまで待ち、エラー出力をすべて受け取る
				return "", errors.Join(fmt.Errorf("claude ended without a result: %s", p.stderr), waitErr)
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
			if preface != "" { // 前提が伝わったので、ここから依頼を始める
				preface = ""
				if err := p.send(userMessage(prompt)); err != nil {
					l.stopProcess()
					return "", fmt.Errorf("send to claude: %w: %s", err, p.stderr)
				}
				continue
			}
			return line.Result, nil
		case <-canceled:
			canceled, deadline = nil, time.After(interruptTimeout)
			// Agent SDKと同じ形の、中断の指示。
			_ = p.send(controlRequest("interrupt-"+strconv.FormatInt(time.Now().UnixNano(), 36), "interrupt"))
		case <-deadline:
			l.broken = true
			return "", ctx.Err()
		}
	}
}

// workspaceNote は、前の作業の続きを頼むときに、環境の何が残っているかを伝える。
func (c *Client) workspaceNote(hasFiles, repository bool) string {
	switch {
	case repository && c.kept != nil:
		return "（環境を起動し直しました。リポジトリの変更と /work のファイルは残っていますが、.gitignore の対象のファイル、node_modules、追加で入れたソフトは消えています）\n\n"
	case repository && !hasFiles:
		return "（環境を起動し直しました。リポジトリの変更は残っていますが、/work に置いたファイルと、追加で入れたソフトは消えています）\n\n"
	case hasFiles:
		return "（環境を起動し直しました。作業フォルダーのファイルは残っていますが、追加で入れたソフトは消えています）\n\n"
	}
	return "（環境を作り直しました。前に作ったファイルと、追加で入れたソフトは消えています）\n\n"
}

// tail は最後の数KBだけを残す。
type tail struct {
	limit int
	mu    sync.Mutex
	data  []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	if over := len(t.data) - t.limit; over > 0 {
		t.data = t.data[over:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.data))
}
