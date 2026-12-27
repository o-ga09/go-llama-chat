package chat

import (
	"context"
	"sync"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

// Worker は、Claudeの作業を進める場所。
type Worker interface {
	// Start は作業を頼む。終わるのは待たない。
	Start(ctx context.Context, turn Turn, env Environment) error
	// Follow は、作業が終わるかctxが終わるまで、変わるたびに最新の状態を渡す。
	// 進んでいなければ、すぐに返る。
	Follow(ctx context.Context, sessionID, messageID string, emit func(Snapshot)) error
	// Live は、会話で作業が進んでいるかと、その最新の状態を返す。始まったばかりなら、messageはnilのことがある。
	Live(ctx context.Context, sessionID string) (message *session.Message, running bool, err error)
	// Stop は作業を止める。止めるものがなければ ErrNotRunning を返す。
	Stop(ctx context.Context, sessionID string) error
	// AnswerAccess は、待っている許可の求めに返事をし、その求めを返す。
	AnswerAccess(ctx context.Context, sessionID, id string, allow bool) (session.AccessRequest, error)
	// Warm は、次の発言に備えて作業環境を起動しておく。
	// keepCurrentなら、ほかの会話の作業環境を止めてまでは用意しない。
	Warm(ctx context.Context, env Environment, keepCurrent bool) error
	// Reset は、作業していない作業環境を捨てる。
	Reset(ctx context.Context) error
	Close()
}

// Turn は、Claudeに任せる1回の作業。依頼の中身は、保存した会話から読む。
type Turn struct {
	ID          string    `json:"id"`
	SessionID   string    `json:"sessionId"`
	MessageID   string    `json:"messageId"`
	RequestedAt time.Time `json:"requestedAt"`
	Consent     Consent   `json:"consent"`
}

// Consent は、利用者がAnthropicに送ることを認めた範囲。
type Consent struct {
	History        bool     `json:"history,omitempty"`
	AllAttachments bool     `json:"allAttachments,omitempty"`
	Attachments    []string `json:"attachments,omitempty"`
	// Resume は、途中で止まった作業の続きを頼むこと。
	Resume bool `json:"resume,omitempty"`
}

// Environment は、用意する作業環境。
type Environment struct {
	// SessionID は、まだ会話が始まっていなければ空。
	SessionID string `json:"sessionId,omitempty"`
	// Resume は、続きを頼むClaude Codeの会話のID。
	Resume     string                  `json:"resume,omitempty"`
	Repository *session.CodeRepository `json:"repository,omitempty"`
}

// Snapshot は、ある時点での発言の状態。
type Snapshot struct {
	// Version は、本文に続きが増えただけなら変わらない。
	Version int             `json:"version"`
	Message session.Message `json:"message"`
}

// finishGrace は、前の作業が終わるのを待ってから、進行中だと断るまでの時間。
const finishGrace = time.Second

// localWorker は、このプロセスの中で作業を進める。
type localWorker struct {
	runner Runner
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu     sync.Mutex
	closed bool
	turns  map[string]*turnState // 会話のIDごと
}

func newLocalWorker(r Runner) *localWorker {
	ctx, cancel := context.WithCancel(context.Background())
	return &localWorker{runner: r, ctx: ctx, cancel: cancel, turns: map[string]*turnState{}}
}

func (w *localWorker) Close() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	w.cancel()
	w.wg.Wait()
}

func (w *localWorker) Start(ctx context.Context, turn Turn, _ Environment) error {
	// 前の作業が、結果を保存し終えたところかもしれない。
	if t := w.turn(turn.SessionID); t != nil {
		waitCtx, cancel := context.WithTimeout(ctx, finishGrace)
		defer cancel()
		t.wait(waitCtx)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return context.Canceled
	}
	if w.turns[turn.SessionID] != nil {
		return errSessionBusy
	}
	turnCtx, cancel := context.WithCancel(w.ctx)
	t := newTurnState(turn, cancel)
	w.turns[turn.SessionID] = t
	w.wg.Go(func() {
		defer cancel()
		w.runner.Run(turnCtx, turn, t)
		w.mu.Lock()
		delete(w.turns, turn.SessionID)
		w.mu.Unlock()
		t.finish()
	})
	return nil
}

func (w *localWorker) turn(sessionID string) *turnState {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.turns[sessionID]
}

func (w *localWorker) Follow(ctx context.Context, sessionID, messageID string, emit func(Snapshot)) error {
	t := w.turn(sessionID)
	if t == nil || t.turn.MessageID != messageID {
		return nil
	}
	for {
		snapshot, done, changed := t.latest()
		if snapshot != nil {
			emit(*snapshot)
		}
		if done {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (w *localWorker) Live(_ context.Context, sessionID string) (*session.Message, bool, error) {
	t := w.turn(sessionID)
	if t == nil {
		return nil, false, nil
	}
	snapshot, _, _ := t.latest()
	if snapshot == nil {
		return nil, true, nil
	}
	return &snapshot.Message, true, nil
}

func (w *localWorker) Stop(_ context.Context, sessionID string) error {
	t := w.turn(sessionID)
	if t == nil {
		return ErrNotRunning
	}
	t.cancel()
	return nil
}

func (w *localWorker) AnswerAccess(_ context.Context, sessionID, id string, allow bool) (session.AccessRequest, error) {
	t := w.turn(sessionID)
	if t == nil {
		return session.AccessRequest{}, ErrNoRequest
	}
	return t.answer(id, allow)
}

func (w *localWorker) Warm(ctx context.Context, env Environment, _ bool) error {
	return w.runner.Delegate.Warm(ctx, env.SessionID, env.Resume, env.Repository)
}

func (w *localWorker) Reset(context.Context) error { return nil } // ログインすると、作業環境の側で捨てる

// turnState は、進んでいる作業の最新の状態と、待っている許可の求め。Runner の Host として使う。
type turnState struct {
	turn   Turn
	cancel context.CancelFunc

	mu       sync.Mutex
	snapshot *Snapshot
	done     bool
	changed  chan struct{} // 変わると閉じ、新しいものに替える
	asked    *session.AccessRequest
	reply    chan bool
}

func newTurnState(turn Turn, cancel context.CancelFunc) *turnState {
	return &turnState{turn: turn, cancel: cancel, changed: make(chan struct{})}
}

func (t *turnState) latest() (snapshot *Snapshot, done bool, changed <-chan struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.snapshot, t.done, t.changed
}

func (t *turnState) notify() {
	close(t.changed)
	t.changed = make(chan struct{})
}

func (t *turnState) finish() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.done = true
	t.notify()
}

// wait は、作業が終わるか、ctxが終わるまで待つ。
func (t *turnState) wait(ctx context.Context) {
	for {
		_, done, changed := t.latest()
		if done {
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return
		}
	}
}

// Publish は Host の実装。
func (t *turnState) Publish(s Snapshot) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.snapshot = &s
	t.notify()
}

// Ask は Host の実装。answer で返事が届くのを待つ。
func (t *turnState) Ask(ctx context.Context, request session.AccessRequest, show func()) bool {
	reply := make(chan bool, 1)
	t.mu.Lock()
	t.asked, t.reply = &request, reply
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.asked, t.reply = nil, nil
		t.mu.Unlock()
	}()
	show()
	select {
	case ok := <-reply:
		return ok
	case <-ctx.Done():
		return false
	}
}

// answer は、待っている求めに返事をする。返事は一度だけ受け付ける。
func (t *turnState) answer(id string, allow bool) (session.AccessRequest, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.asked == nil || t.asked.ID != id {
		return session.AccessRequest{}, ErrNoRequest
	}
	request := *t.asked
	t.asked = nil
	t.reply <- allow
	return request, nil
}
