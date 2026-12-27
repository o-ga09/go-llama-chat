// Package chat は会話を進める。画面、CLI、クラウドのジョブのどれからも、同じ処理を使う。
//
// Claudeへの委任は、頼んだ相手の接続とは別に Worker の中で進む。画面を閉じても止まらず、開き直せば続きを見られる。
package chat

import (
	"context"
	"errors"
	"iter"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/claude"
	"github.com/o-ga09/go-llama-chat/internal/session"
)

var (
	// ErrConflict は、すでに答えたか、続きを話したため、提案への返事を受け付けられないことを表す。
	ErrConflict = errors.New("the delegation can no longer be answered")
	// ErrNotRunning は、止める作業がないことを表す。
	ErrNotRunning = errors.New("no task is running")
	// ErrNoRequest は、返事を待っている許可の求めがないことを表す。
	ErrNoRequest = errors.New("access request not found")

	// ErrGenerate と ErrSave は、利用者にそのまま見せられる失敗の理由。
	ErrGenerate = errors.New("応答の生成に失敗しました")
	ErrSave     = errors.New("応答の保存に失敗しました")
)

// Generator は会話の続きを生成するLLM。
type Generator interface {
	// ModelName は画面に表示するモデル名を返す。
	ModelName() string
	// Generate は会話全体を受け取り、応答をトークン単位で順に返す。
	// エラーを返した時点で生成は終わる。ctxがキャンセルされたら速やかに終了すること。
	Generate(ctx context.Context, messages []session.Message) iter.Seq2[string, error]
	// AskYesNo は、会話とは別に「はい」か「いいえ」で答えさせる。Claudeに任せるかの判断に使う。
	AskYesNo(ctx context.Context, question string) (bool, error)
}

// Output は、応答の途中経過の届け先。
type Output interface {
	// Delta は本文の続きを届ける。
	Delta(text string)
	// Message は発言全体の最新の状態を届ける。それまでに届けた内容と置き換えさせる。
	Message(m session.Message)
}

// 応答する相手。
const (
	TargetAuto   = "auto"
	TargetLocal  = "local"
	TargetClaude = "claude"
)

// Config は会話を進めるために使うもの。
type Config struct {
	Runner
	// Generator は手元のモデル。nilなら、すべての発言にClaudeが答える。
	Generator Generator
	// Settings はClaudeへの委任の設定。
	Settings *claude.SettingsStore
	// Worker は、Claudeの作業を進める場所。nilなら、このプロセスの中で進める。
	Worker Worker
}

// Chat は会話を進める。使い終わったら Close を呼ぶこと。
type Chat struct {
	Config
	starting sync.Map // 作業を頼んでいる途中の会話のIDと、*startingTurn
}

// startingTurn は、作業が始まる前に、停止の指示が届いたかを覚えておく。
type startingTurn struct {
	mu      sync.Mutex
	stopped bool
}

// New は Chat を作る。
func New(cfg Config) *Chat {
	if cfg.Worker == nil {
		cfg.Worker = newLocalWorker(cfg.Runner)
	}
	return &Chat{Config: cfg}
}

// Close は、このプロセスの中で進めている作業を止め、そこまでの結果を保存する。ジョブの作業は止めない。
func (c *Chat) Close() { c.Worker.Close() }

// Request は利用者の発言。
type Request struct {
	SessionID string
	// Target は応答する相手。autoなら、手元のモデルに任せられるかを判断する。
	Target string
	// Repository は、Claudeに扱わせるリポジトリ。会話で最初に指定したものだけを使う。
	Repository  *session.CodeRepository
	Text        string
	Attachments []session.Attachment
}

// Reply は、受け付けた発言への応答を進め、終わるまで経過をoutに届ける。
//
// ctxが終わると、手元のモデルは生成をやめる。Claudeの作業は止まらず、届けるのをやめるだけになる。
type Reply func(ctx context.Context, out Output) error

// Send は発言を保存し、誰が答えるかを決める。応答は、返した Reply を呼ぶと始まる。
func (c *Chat) Send(ctx context.Context, req Request) (Reply, error) {
	if c.Generator == nil {
		req.Target = TargetClaude
	}
	repository, err := c.repository(req.Repository, req.Target == TargetClaude)
	if err != nil {
		return nil, err
	}
	conversation, err := c.Sessions.Update(ctx, req.SessionID, func(s *session.Session) {
		s.Append(session.RoleUser, req.Text, time.Now(), req.Attachments...)
		// すでに任せた後は、作業環境を作り直すことになるので変えない。
		if s.Repository == nil && !delegated(s.Messages) {
			s.Repository = repository
		}
	})
	if err != nil {
		return nil, err
	}
	history := conversation.Messages
	message := session.NewMessage(session.RoleAssistant, "", time.Now())
	message.Delegation = c.decide(ctx, req.Target, history[len(history)-1])
	switch {
	case message.Delegation == nil:
		return c.generate(req.SessionID, history, message), nil
	case message.Delegation.Status == session.DelegationRunning:
		return c.delegate(conversation, message, Consent{History: true, AllAttachments: true}), nil
	}
	return c.settle(req.SessionID, message), nil
}

// repository は、使ってよいリポジトリかを確かめる。作業フォルダーの名前は、外からは指定させない。
func (c *Chat) repository(r *session.CodeRepository, toClaude bool) (*session.CodeRepository, error) {
	if r == nil || !toClaude {
		return nil, nil
	}
	if err := c.Delegate.ValidateRepository(*r); err != nil {
		return nil, errors.Join(claude.ErrRepository, err)
	}
	return &session.CodeRepository{Path: r.Path, GitHub: r.GitHub}, nil
}

// decide は、発言への応答をどう進めるかを決める。手元のモデルで答えるならnilを返す。
func (c *Chat) decide(ctx context.Context, target string, message session.Message) *session.Delegation {
	if target != TargetClaude && target != TargetAuto {
		return nil
	}
	status, err := c.Delegate.Status(ctx)
	if err != nil {
		slog.Error("claude status", "error", err)
		if target != TargetClaude {
			return nil
		}
	}
	d := &session.Delegation{ID: session.NewDelegationID(), Status: session.DelegationRunning}
	if target == TargetAuto {
		// 準備ができるまでは、添付のように確実に必要なときだけ案内する。
		if !status.Settings.Suggest || !status.Ready() && len(message.Attachments) == 0 {
			return nil
		}
		d.Reason, err = claude.Judge(ctx, c.Generator, message)
		if err != nil {
			slog.Error("judge delegation", "error", err)
			return nil
		}
		if d.Reason == "" {
			return nil
		}
		if status.Settings.Mode.Asks() {
			d.Status = session.DelegationProposed
		}
	}
	if !status.Ready() {
		d.Status = session.DelegationSetup
	}
	return d
}

// 提案や、途中で止まった作業への返事。
const (
	ActionStart   = "start"
	ActionResume  = "resume"
	ActionDecline = "decline"
)

// Answer は、提案への返事。
type Answer struct {
	Action string
	// Attachments は、送ってよい添付のID。
	Attachments []string
	// History は、これまでの会話も送ってよいか。
	History bool
}

// Answer は、提案への返事を受けて、同じ発言の中で応答を続ける。
func (c *Chat) Answer(ctx context.Context, sessionID, messageID string, answer Answer) (Reply, error) {
	conversation, err := c.Get(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	last := len(conversation.Messages) - 1
	if last < 1 || conversation.Messages[last].ID != messageID || !c.canAnswer(answer.Action, conversation.Messages[last].Delegation) {
		return nil, ErrConflict
	}
	message := conversation.Messages[last]
	if answer.Action == ActionDecline {
		message.Delegation, message.Content = nil, ""
		return c.generate(sessionID, conversation.Messages[:last], message), nil
	}
	resume := answer.Action == ActionResume
	return c.delegate(conversation, message, Consent{
		History: answer.History || resume, AllAttachments: resume, Attachments: answer.Attachments, Resume: resume,
	}), nil
}

func (c *Chat) canAnswer(action string, d *session.Delegation) bool {
	if d == nil {
		return false
	}
	switch action {
	case ActionStart:
		return d.Status == session.DelegationProposed || d.Status == session.DelegationSetup
	case ActionResume:
		return d.Status == session.DelegationFailed || d.Status == session.DelegationStopped
	case ActionDecline:
		return c.Generator != nil && d.Status != session.DelegationDone && !d.Active()
	}
	return false
}

// generate は手元のモデルで応答する。
func (c *Chat) generate(sessionID string, history []session.Message, message session.Message) Reply {
	return func(ctx context.Context, out Output) error {
		var content strings.Builder
		var genErr error
		for token, err := range c.Generator.Generate(ctx, answered(history)) {
			if err != nil {
				genErr = err
				break
			}
			content.WriteString(token)
			out.Delta(token)
		}
		message.Content = content.String()
		if genErr != nil && ctx.Err() == nil {
			slog.Error("generate reply", "session", sessionID, "error", genErr)
		}
		// 停止操作で接続が切れても、そこまでの応答は履歴に残す。
		saveErr := c.save(ctx, sessionID, message)
		if genErr != nil {
			return ErrGenerate
		}
		return saveErr
	}
}

// answered は、提案したまま答えていない発言を除く。空の発言は、モデルを混乱させる。
func answered(history []session.Message) []session.Message {
	return slices.DeleteFunc(slices.Clone(history), func(m session.Message) bool {
		return m.Role == session.RoleAssistant && m.Content == ""
	})
}

// settle は、作業を始めずに発言を保存する。
func (c *Chat) settle(sessionID string, message session.Message) Reply {
	return func(ctx context.Context, out Output) error {
		out.Message(message)
		return c.save(ctx, sessionID, message)
	}
}

func (c *Chat) save(ctx context.Context, sessionID string, message session.Message) error {
	if err := c.saveMessage(context.WithoutCancel(ctx), sessionID, message); err != nil {
		slog.Error("save reply", "session", sessionID, "error", err)
		return ErrSave
	}
	return nil
}

// delegate はClaudeに任せ、経過を届ける。
func (c *Chat) delegate(conversation *session.Session, message session.Message, consent Consent) Reply {
	d := *message.Delegation
	message.Delegation, message.Content = &d, ""
	return func(ctx context.Context, out Output) error {
		d.Status, d.Error = session.DelegationRunning, ""
		status, err := c.Delegate.Status(ctx)
		switch {
		case err != nil:
			slog.Error("claude status", "error", err)
			fail(&message, err)
			return c.settle(conversation.ID, message)(ctx, out)
		case !status.Ready():
			d.Status = session.DelegationSetup
			return c.settle(conversation.ID, message)(ctx, out)
		case ctx.Err() != nil: // 誰が答えるかを決めている間に、止められた
			d.Status = session.DelegationStopped
			return c.settle(conversation.ID, message)(ctx, out)
		}
		turn := Turn{ID: session.NewDelegationID(), SessionID: conversation.ID, MessageID: message.ID, RequestedAt: time.Now(), Consent: consent}
		if d.StartedAt.IsZero() { // 続きから再開したときは、最初の時刻と経過を残す
			d.StartedAt = turn.RequestedAt
		}
		starting := &startingTurn{}
		c.starting.Store(conversation.ID, starting)
		out.Message(message)
		if err := c.start(context.WithoutCancel(ctx), conversation, message, turn, starting); err != nil {
			if errors.Is(err, ErrSave) {
				return err
			}
			slog.Error("start delegation", "session", conversation.ID, "error", err)
			fail(&message, err)
			return c.settle(conversation.ID, message)(ctx, out)
		}
		return c.Follow(ctx, conversation.ID, message.ID, out)
	}
}

// start は作業を頼む。頼んでいる間に停止の指示が届いていれば、すぐに止める。
func (c *Chat) start(ctx context.Context, conversation *session.Session, message session.Message, turn Turn, starting *startingTurn) error {
	defer c.starting.CompareAndDelete(conversation.ID, starting)
	// 作業する側は、保存した会話から依頼を読む。
	if err := c.save(ctx, conversation.ID, message); err != nil {
		return err
	}
	_, resume := lastClaudeSession(conversation.Messages)
	if err := c.Worker.Start(ctx, turn, Environment{SessionID: conversation.ID, Resume: resume, Repository: conversation.Repository}); err != nil {
		return err
	}
	starting.mu.Lock()
	defer starting.mu.Unlock()
	c.starting.CompareAndDelete(conversation.ID, starting)
	if starting.stopped {
		if err := c.Worker.Stop(ctx, conversation.ID); err != nil && !errors.Is(err, ErrNotRunning) {
			slog.Error("stop delegation", "session", conversation.ID, "error", err)
		}
	}
	return nil
}

// Follow は、進んでいる作業の経過を、終わるまで届ける。もう終わっていれば、結果だけを届ける。
func (c *Chat) Follow(ctx context.Context, sessionID, messageID string, out Output) error {
	var last *Snapshot
	err := c.Worker.Follow(ctx, sessionID, messageID, func(s Snapshot) {
		if last != nil && s.Version == last.Version && strings.HasPrefix(s.Message.Content, last.Message.Content) {
			if added := s.Message.Content[len(last.Message.Content):]; added != "" {
				out.Delta(added)
			}
		} else {
			out.Message(s.Message)
		}
		last = &s
	})
	if err != nil || ctx.Err() != nil {
		return errors.Join(err, ctx.Err())
	}
	conversation, err := c.Get(ctx, sessionID)
	if err != nil {
		return err
	}
	message := conversation.Message(messageID)
	if message == nil {
		return session.ErrNotFound
	}
	out.Message(*message)
	return nil
}

// Stop は、会話で進んでいるClaudeの作業を止める。終わるのは待たない。
func (c *Chat) Stop(ctx context.Context, sessionID string) error {
	if v, ok := c.starting.Load(sessionID); ok {
		starting := v.(*startingTurn)
		starting.mu.Lock()
		current, waiting := c.starting.Load(sessionID)
		waiting = waiting && current == v
		starting.stopped = waiting
		starting.mu.Unlock()
		if waiting {
			return nil
		}
	}
	return c.Worker.Stop(ctx, sessionID)
}

// AnswerAccess は、許可の求めに返事をする。rememberなら、次からは尋ねないように設定する。
func (c *Chat) AnswerAccess(ctx context.Context, sessionID, id string, allow, remember bool) error {
	request, err := c.Worker.AnswerAccess(ctx, sessionID, id, allow)
	if err != nil || !allow || !remember || request.GroupID == "" {
		return err
	}
	_, err = c.Settings.Update(func(settings *claude.Settings) {
		if !slices.Contains(settings.AllowedHosts, request.GroupID) {
			settings.AllowedHosts = append(settings.AllowedHosts, request.GroupID)
		}
	})
	return err
}

// Warm は、最初の発言を待たせないように、作業環境を起動しておく。
// sessionIDが空なら、まだ始まっていない会話のために用意する。
// keepCurrentなら、ほかの会話の作業環境を止めてまでは用意しない。
func (c *Chat) Warm(ctx context.Context, sessionID string, repository *session.CodeRepository, keepCurrent bool) error {
	repository, err := c.repository(repository, true)
	if err != nil {
		return err
	}
	env := Environment{SessionID: sessionID, Repository: repository}
	if sessionID != "" {
		conversation, err := c.Sessions.Get(ctx, sessionID)
		if err != nil {
			return err
		}
		_, env.Resume = lastClaudeSession(conversation.Messages)
		if conversation.Repository != nil {
			env.Repository = conversation.Repository
		}
	}
	if err := c.Worker.Warm(ctx, env, keepCurrent); err != nil {
		slog.Warn("warm up claude", "error", err) // 発言したときに起動すればよい
	}
	return nil
}

// Reset は、ログインし直したときに、前のログイン情報を使っている作業環境を捨てる。
func (c *Chat) Reset(ctx context.Context) {
	if err := c.Worker.Reset(ctx); err != nil {
		slog.Error("reset worker", "error", err)
	}
}

// Get は会話を、保存した後に変わる状態も反映して返す。
func (c *Chat) Get(ctx context.Context, id string) (*session.Session, error) {
	conversation, err := c.Sessions.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(conversation.Messages, func(m session.Message) bool { return m.Delegation.Active() }) {
		starting := c.isStarting(id)
		live, running, err := c.Worker.Live(ctx, id)
		if err != nil {
			return nil, err
		}
		// 読んだ後に終わった作業を、止まったと見間違えないように、読み直す。
		if conversation, err = c.Sessions.Get(ctx, id); err != nil {
			return nil, err
		}
		for i := range conversation.Messages {
			m := &conversation.Messages[i]
			switch {
			case !m.Delegation.Active():
			case live != nil && live.ID == m.ID:
				*m = *live
			case running || starting || c.isStarting(id):
			default: // 作業の途中でアプリが終了した
				interrupt(m.Delegation, session.DelegationStopped)
			}
		}
	}
	c.Refresh(ctx, conversation)
	return conversation, nil
}

func (c *Chat) isStarting(sessionID string) bool {
	_, ok := c.starting.Load(sessionID)
	return ok
}

// Refresh は、作ったファイルとリポジトリの、いまの状態を反映する。
func (c *Chat) Refresh(ctx context.Context, conversation *session.Session) {
	hasFiles := c.Workspaces.Exists(conversation.ID)
	stored := c.storedFiles(ctx, conversation)
	for _, m := range conversation.Messages {
		d := m.Delegation
		if d == nil {
			continue
		}
		for i := range d.Files {
			if name := d.Files[i].StoredPath; name != "" {
				d.Files[i].Expired = stored != nil && !stored[name]
			} else {
				d.Files[i].Expired = !hasFiles
			}
		}
		if d.Repository != nil && conversation.Repository != nil {
			d.Repository.Importable = d.Repository.Commits > 0 && c.Delegate.CanImport(conversation.ID, *conversation.Repository)
		}
	}
}

// storedFiles は、保存先に写したファイルのうち残っているものを返す。写していないか、確かめられなければnilを返す。
func (c *Chat) storedFiles(ctx context.Context, conversation *session.Session) map[string]bool {
	if !slices.ContainsFunc(conversation.Messages, func(m session.Message) bool {
		return m.Delegation != nil && slices.ContainsFunc(m.Delegation.Files, func(f session.DelegationFile) bool { return f.StoredPath != "" })
	}) {
		return nil
	}
	stored, err := c.Workspaces.Stored(ctx, conversation.ID)
	if err != nil {
		slog.Warn("list stored files", "session", conversation.ID, "error", err)
		return nil
	}
	return stored
}

func delegated(messages []session.Message) bool {
	_, id := lastClaudeSession(messages)
	return id != ""
}

// lastClaudeSession は、最後にClaudeに任せた発言の位置と、Claude Code側の会話のIDを返す。
func lastClaudeSession(messages []session.Message) (index int, id string) {
	for i, m := range slices.Backward(messages) {
		if m.Delegation != nil && m.Delegation.ClaudeSessionID != "" {
			return i, m.Delegation.ClaudeSessionID
		}
	}
	return -1, ""
}
