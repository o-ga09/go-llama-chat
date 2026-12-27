package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/claude"
	"github.com/o-ga09/go-llama-chat/internal/session"
	"github.com/o-ga09/go-llama-chat/internal/storage"
)

// ジョブは外からの通信を受けられないため、保存先の2つのファイルでやりとりする。
// 同じオブジェクトへの書き込みは毎秒1回までなので、書き込む側ごとにファイルを分ける。
const (
	// orderName は、サービスからジョブへの指示。
	orderName = ".go-llama-chat/job-order.json"
	// progressName は、ジョブからサービスへの経過。
	progressName = ".go-llama-chat/job-progress.json"

	// maxReadFailures は、経過を続けて読めないときに、届けるのを諦めるまでの回数。
	maxReadFailures = 5
	// finishAttempts は、前の作業が終わったかを確かめ直してから、進行中だと断るまでの回数。
	finishAttempts = 3
)

// Timing は、ジョブとのやりとりの間隔。
type Timing struct {
	// Poll は、読み書きの間隔。
	Poll time.Duration
	// Heartbeat は、変化がなくても、ジョブが動いていることを知らせる間隔。
	Heartbeat time.Duration
	// Lost は、知らせが途絶えてから、ジョブが止まったとみなすまでの時間。
	Lost time.Duration
	// Boot は、起動を指示してから、ジョブが動き出すまで待つ時間。
	Boot time.Duration
}

// DefaultTiming は、Cloud Runのジョブに合わせた間隔を返す。
func DefaultTiming() Timing {
	return Timing{Poll: time.Second, Heartbeat: 15 * time.Second, Lost: time.Minute, Boot: 5 * time.Minute}
}

// order は、ジョブへの指示。Jobが空なら、動いているべきジョブはない。
//
// 同時に動かすジョブは1つだけにする。Claudeのログイン情報を複数のジョブが同時に更新すると、
// ログインが切れるおそれがあるため。Jobと違う名前のジョブは、自分から終わる。
type order struct {
	Job        string    `json:"job"`
	LaunchedAt time.Time `json:"launchedAt,omitzero"`
	// Environment は、起動したらすぐに用意する作業環境。
	Environment Environment `json:"environment"`
	Turn        *Turn       `json:"turn,omitempty"`
	// Stop は、止める作業のID。
	Stop string `json:"stop,omitempty"`
	// Answers は、許可の求めへの返事。
	Answers map[string]bool `json:"answers,omitempty"`
}

// progress は、ジョブの経過。
type progress struct {
	Job     string    `json:"job"`
	AliveAt time.Time `json:"aliveAt"`
	// Turn は、最後に受け取った作業のID。
	Turn string `json:"turn,omitempty"`
	// Done は、Turnが終わり、結果を会話に保存したこと。
	Done     bool      `json:"done,omitempty"`
	Snapshot *Snapshot `json:"snapshot,omitempty"`
}

// errChanged は、読んだ後に指示が変わっていたことを表す。
var errChanged = errors.New("the job order has changed")

// mailbox は、サービスとジョブの受け渡しの場所。
type mailbox struct {
	data storage.Store
}

func (m mailbox) order(ctx context.Context) (order, []byte, error) {
	var o order
	raw, err := m.read(ctx, orderName, &o)
	return o, raw, err
}

func (m mailbox) progress(ctx context.Context) (progress, error) {
	var p progress
	_, err := m.read(ctx, progressName, &p)
	return p, err
}

// read は、まだなければ、vを変えずにnilを返す。
func (m mailbox) read(ctx context.Context, name string, v any) ([]byte, error) {
	raw, err := m.data.Read(ctx, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return nil, fmt.Errorf("decode %s: %w", name, err)
	}
	return raw, nil
}

// replace は、seenを読んだときから変わっていなければ、指示を置き換える。変わっていれば errChanged を返す。
func (m mailbox) replace(ctx context.Context, seen []byte, next order) error {
	return m.data.Update(ctx, orderName, func(old []byte) ([]byte, error) {
		if !bytes.Equal(old, seen) {
			return nil, errChanged
		}
		return json.Marshal(next)
	})
}

// report は経過を書く。別のジョブに代わっていれば errSuperseded を返す。
func (m mailbox) report(ctx context.Context, p progress, first bool) error {
	return m.data.Update(ctx, progressName, func(old []byte) ([]byte, error) {
		var current progress
		if old != nil {
			if err := json.Unmarshal(old, &current); err != nil && !first {
				return nil, err
			}
		}
		if (current.Job == p.Job) == first { // 起動が重なったか、ほかのジョブに代わった
			return nil, errSuperseded
		}
		return json.Marshal(p)
	})
}

// JobWorker は、別のマシンで動くジョブに作業を頼む。ジョブの側は RunJob が受け持つ。
type JobWorker struct {
	Sessions session.Repository
	Log      *claude.Log
	Data     storage.Store
	// Launch はジョブの起動を指示する。動き出すのは待たない。
	Launch func(ctx context.Context) error
	Timing Timing
}

var _ Worker = (*JobWorker)(nil)

func (w *JobWorker) mailbox() mailbox { return mailbox{data: w.Data} }

// jobState は、ある時点での指示と経過。
type jobState struct {
	order    order
	raw      []byte
	progress progress
}

func (w *JobWorker) state(ctx context.Context) (s jobState, err error) {
	// 指示を後に読む。先に読むと、間に代わったジョブの経過を、前のジョブのものと取り違える。
	if s.progress, err = w.mailbox().progress(ctx); err != nil {
		return s, err
	}
	s.order, s.raw, err = w.mailbox().order(ctx)
	return s, err
}

// started は、ジョブが動き出したかを返す。
func (s jobState) started() bool { return s.order.Job != "" && s.progress.Job == s.order.Job }

// alive は、ジョブが動いているか、動き出すのを待っているかを返す。
func (s jobState) alive(t Timing) bool {
	switch {
	case s.order.Job == "":
		return false
	case s.started():
		return time.Since(s.progress.AliveAt) < t.Lost
	}
	return time.Since(s.order.LaunchedAt) < t.Boot
}

// received は、頼んだ作業をジョブが受け取ったかを返す。
func (s jobState) received() bool {
	return s.order.Turn != nil && s.started() && s.progress.Turn == s.order.Turn.ID
}

// unfinished は、頼んだ作業がまだ終わっていないことを返す。ジョブが止まっていることもある。
func (s jobState) unfinished() bool {
	return s.order.Turn != nil && (!s.received() || !s.progress.Done)
}

// working は、会話の作業が進んでいるかを返す。
func (s jobState) working(sessionID string) bool {
	return s.unfinished() && s.order.Turn.SessionID == sessionID
}

// serves は、いまの作業環境を使い続けられるかを返す。
func (s jobState) serves(env Environment, t Timing) bool {
	current := s.order.Environment
	return s.alive(t) && claude.SameRepository(current.Repository, env.Repository) &&
		(current.SessionID == env.SessionID || current.SessionID == "" && env.Resume == "")
}

func (w *JobWorker) Close() {} // ジョブの作業は、サービスが終わっても続ける

func (w *JobWorker) Start(ctx context.Context, turn Turn, env Environment) error {
	return w.request(ctx, env, &turn)
}

func (w *JobWorker) Warm(ctx context.Context, env Environment, keepCurrent bool) error {
	if keepCurrent {
		s, err := w.state(ctx)
		if err != nil || s.alive(w.Timing) {
			return err
		}
	}
	err := w.request(ctx, env, nil)
	if errors.Is(err, errSessionBusy) || errors.Is(err, errWorkerBusy) {
		return nil // 作業を止めてまで用意しない
	}
	return err
}

// request は、作業環境と作業を頼み、必要ならジョブを起動する。turnがnilなら、作業環境だけを用意させる。
func (w *JobWorker) request(ctx context.Context, env Environment, turn *Turn) error {
	for attempt := 0; ; attempt++ {
		s, err := w.state(ctx)
		if err != nil {
			return err
		}
		if s.unfinished() {
			switch {
			case s.alive(w.Timing) && turn != nil && attempt < finishAttempts:
				// 前の作業が、結果を保存し終えたところかもしれない。
				select {
				case <-time.After(w.Timing.Poll):
				case <-ctx.Done():
					return ctx.Err()
				}
				continue
			case !s.alive(w.Timing):
				if err := w.abandon(ctx, s); err != nil {
					return err
				}
				continue
			case s.order.Turn.SessionID == env.SessionID:
				return errSessionBusy
			default:
				return errWorkerBusy
			}
		}
		reuse := s.serves(env, w.Timing)
		if reuse && turn == nil {
			return nil
		}
		next := order{Job: s.order.Job, LaunchedAt: s.order.LaunchedAt, Environment: env, Turn: turn}
		if !reuse {
			next.Job, next.LaunchedAt = session.NewDelegationID(), time.Now()
		}
		err = w.mailbox().replace(ctx, s.raw, next)
		if errors.Is(err, errChanged) {
			continue
		}
		if err != nil || reuse {
			return err
		}
		if err := w.Launch(ctx); err != nil {
			return errors.Join(fmt.Errorf("launch job: %w", err), w.dismiss(ctx, next.Job))
		}
		return nil
	}
}

// dismiss は、ジョブを要らなくする。すでに別のジョブに代わっていれば、何もしない。
func (w *JobWorker) dismiss(ctx context.Context, job string) error {
	o, raw, err := w.mailbox().order(ctx)
	if err != nil || o.Job != job {
		return err
	}
	if err := w.mailbox().replace(ctx, raw, order{}); !errors.Is(err, errChanged) {
		return err
	}
	return nil
}

// abandon は、ジョブが止まったために終わらなかった作業を、止まったものとして会話に残す。
func (w *JobWorker) abandon(ctx context.Context, s jobState) error {
	slog.Warn("the job is gone", "job", s.order.Job, "started", s.started(), "alive_at", s.progress.AliveAt)
	if err := w.record(ctx, s, func(m *session.Message) {
		fail(m, &claude.TaskError{Message: interruptedMessage})
	}); err != nil {
		return err
	}
	return w.dismiss(ctx, s.order.Job)
}

// record は、ジョブの代わりに、作業の終わりを会話に残す。
func (w *JobWorker) record(ctx context.Context, s jobState, finish func(m *session.Message)) error {
	turn := s.order.Turn
	changed := false
	conversation, err := w.Sessions.Update(ctx, turn.SessionID, func(conversation *session.Session) {
		changed = false
		m := conversation.Message(turn.MessageID)
		if m == nil || !m.Delegation.Active() {
			return // ジョブが保存し終えていた
		}
		if s.received() && s.progress.Snapshot != nil {
			*m = s.progress.Snapshot.Message
		}
		m.Delegation.DurationMS += time.Since(turn.RequestedAt).Milliseconds()
		finish(m)
		changed = true
	})
	if errors.Is(err, session.ErrNotFound) || err == nil && !changed {
		return nil
	}
	if err != nil {
		return err
	}
	writeLog(w.Log, conversation.Summary, conversation.Message(turn.MessageID).Delegation)
	return nil
}

// check は、会話の作業が進んでいれば、いまの状態を返す。ジョブが止まっていれば、後始末をしてnilを返す。
func (w *JobWorker) check(ctx context.Context, sessionID string) (*jobState, error) {
	s, err := w.state(ctx)
	if err != nil || !s.working(sessionID) {
		return nil, err
	}
	if !s.alive(w.Timing) {
		return nil, w.abandon(ctx, s)
	}
	return &s, nil
}

// snapshot は、画面に見せる状態を返す。ジョブが動き出すまでは、起動中として見せる。
// 動いているジョブが作業を受け取るまでの間は、起動していないので、手順を見せない。
func (w *JobWorker) snapshot(ctx context.Context, s *jobState) (*Snapshot, error) {
	if s.received() && s.progress.Snapshot != nil {
		return s.progress.Snapshot, nil
	}
	conversation, err := w.Sessions.Get(ctx, s.order.Turn.SessionID)
	if err != nil {
		return nil, err
	}
	m := conversation.Message(s.order.Turn.MessageID)
	if m == nil || !m.Delegation.Active() {
		return nil, nil
	}
	if !s.started() {
		m.Delegation.Steps = append(m.Delegation.Steps, claude.StartStep(session.StepRunning))
	}
	return &Snapshot{Version: -1, Message: *m}, nil
}

func (w *JobWorker) Follow(ctx context.Context, sessionID, messageID string, emit func(Snapshot)) error {
	ticker := time.NewTicker(w.Timing.Poll)
	defer ticker.Stop()
	var last []byte
	for failures := 0; ; {
		s, err := w.check(ctx, sessionID)
		if err == nil && (s == nil || s.order.Turn.MessageID != messageID) {
			return nil
		}
		var snapshot *Snapshot
		if err == nil && (last == nil || s.received()) { // 起動を待つ間は、一度だけ届ければよい
			snapshot, err = w.snapshot(ctx, s)
		}
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil:
			if failures++; failures >= maxReadFailures {
				return err
			}
			slog.Warn("follow job", "error", err)
		default:
			failures = 0
		}
		switch {
		case snapshot != nil:
			raw, err := json.Marshal(snapshot)
			if err != nil {
				return err
			}
			if !bytes.Equal(raw, last) {
				last = raw
				emit(*snapshot)
			}
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (w *JobWorker) Live(ctx context.Context, sessionID string) (*session.Message, bool, error) {
	s, err := w.check(ctx, sessionID)
	if err != nil || s == nil {
		return nil, false, err
	}
	snapshot, err := w.snapshot(ctx, s)
	if err != nil || snapshot == nil {
		return nil, false, err
	}
	return &snapshot.Message, true, nil
}

func (w *JobWorker) Stop(ctx context.Context, sessionID string) error {
	for {
		s, err := w.check(ctx, sessionID)
		if err != nil {
			return err
		}
		if s == nil {
			return ErrNotRunning
		}
		next := s.order
		if s.received() {
			next.Stop = next.Turn.ID
		} else {
			next.Turn = nil // まだ始めていないので、頼まなかったことにする。作業環境は次の発言で使う
		}
		err = w.mailbox().replace(ctx, s.raw, next)
		if errors.Is(err, errChanged) {
			continue
		}
		if err != nil || next.Turn != nil {
			return err
		}
		return w.record(ctx, *s, func(m *session.Message) { interrupt(m.Delegation, session.DelegationStopped) })
	}
}

func (w *JobWorker) AnswerAccess(ctx context.Context, sessionID, id string, allow bool) (session.AccessRequest, error) {
	for {
		s, err := w.check(ctx, sessionID)
		if err != nil {
			return session.AccessRequest{}, err
		}
		if s == nil || !s.received() || s.progress.Snapshot == nil {
			return session.AccessRequest{}, ErrNoRequest
		}
		request := s.progress.Snapshot.Message.Delegation.Access
		if _, answered := s.order.Answers[id]; answered || request == nil || request.ID != id {
			return session.AccessRequest{}, ErrNoRequest
		}
		next := s.order
		next.Answers = maps.Clone(next.Answers)
		if next.Answers == nil {
			next.Answers = map[string]bool{}
		}
		next.Answers[id] = allow
		err = w.mailbox().replace(ctx, s.raw, next)
		if errors.Is(err, errChanged) {
			continue
		}
		return *request, err
	}
}

// Reset は、作業していないジョブを終わらせる。次の発言で、新しいログイン情報を使うジョブが起動する。
func (w *JobWorker) Reset(ctx context.Context) error {
	s, err := w.state(ctx)
	if err != nil || s.order.Job == "" || s.unfinished() {
		return err
	}
	return w.dismiss(ctx, s.order.Job)
}
