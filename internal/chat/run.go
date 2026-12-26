package chat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/claude"
	"github.com/o-ga09/go-llama-chat/internal/session"
)

// Delegate は依頼をClaudeに任せる。*claude.Client が実装する。
type Delegate interface {
	Status(ctx context.Context) (claude.Status, error)
	Run(ctx context.Context, task claude.Task, emit func(claude.Event)) (claude.Result, error)
	// CanResume は、Claude Codeの会話の続きを頼めるかを返す。
	CanResume(ctx context.Context, claudeSessionID string) bool
	// Warm は、次の発言に備えて作業環境を起動しておく。
	Warm(ctx context.Context, sessionID, resume string, repository *session.CodeRepository) error
	ValidateRepository(r session.CodeRepository) error
	// CheckCommand は、発言がこのアプリで使えないスラッシュコマンドなら、理由を返す。
	CheckCommand(ctx context.Context, r *session.CodeRepository, text string) error
	// CanImport は、手元に取り込めるコミットがあるかを返す。
	CanImport(sessionID string, r session.CodeRepository) bool
}

const (
	sentMessage = "メッセージ"
	sentHistory = "これまでの会話"
	// interruptedMessage は、作業していたジョブがなくなったときに見せる理由。
	interruptedMessage = "作業環境が止まったため、作業が途中で止まりました。"
)

var (
	// errSessionBusy は、同じ会話で別の作業が進んでいることを表す。
	errSessionBusy = claude.ErrBusy
	// errWorkerBusy は、別の会話の作業が進んでいて、同時には始められないことを表す。
	errWorkerBusy = errors.New("another session is using the job")
	// errSuperseded は、別のジョブが代わりに動いていて、結果を保存してはいけないことを表す。
	errSuperseded = errors.New("superseded by another job")
)

// Runner は、保存した会話から依頼を組み立ててClaudeに任せ、結果を会話に保存する。
type Runner struct {
	Sessions    session.Repository
	Attachments session.AttachmentStore
	Delegate    Delegate
	Log         *claude.Log
	Workspaces  *claude.Workspaces
	// StoreFiles は、作ったファイルを保存先に写し、このプロセスの外からも見られるようにすること。
	StoreFiles bool
}

// Host は、作業の経過の届け先。
type Host interface {
	Publish(s Snapshot)
	// Ask は、showで求めを見せてから、返事かctxの終わりを待つ。一度に1つだけ呼ばれる。
	Ask(ctx context.Context, request session.AccessRequest, show func()) bool
}

// Run は、作業が終わって結果を保存するまで待つ。
func (r Runner) Run(ctx context.Context, turn Turn, host Host) {
	// 止められた後でも、結果は保存する。
	saveCtx := context.WithoutCancel(ctx)
	conversation, err := r.Sessions.Get(saveCtx, turn.SessionID)
	if err != nil {
		slog.Error("read session", "session", turn.SessionID, "error", err)
		return
	}
	i := slices.IndexFunc(conversation.Messages, func(m session.Message) bool { return m.ID == turn.MessageID })
	if i < 1 || conversation.Messages[i].Delegation == nil {
		slog.Error("the message to answer is missing", "session", turn.SessionID, "message", turn.MessageID)
		return
	}
	run := &turnRun{Runner: r, turn: turn, host: host, conversation: conversation, message: conversation.Messages[i]}
	var result claude.Result
	status, err := r.Delegate.Status(ctx)
	if err == nil && !status.Ready() {
		err = claude.ErrNotReady
	}
	request := conversation.Messages[i-1].Content
	run.command = claude.CommandName(request)
	if err == nil {
		err = r.Delegate.CheckCommand(ctx, conversation.Repository, request)
	}
	if err == nil {
		err = r.Workspaces.Restore(ctx, turn.SessionID) // 残っているファイルによって、依頼に添えるものが変わる
	}
	if err == nil {
		task := r.task(ctx, conversation, conversation.Messages[:i], &run.message, turn.Consent)
		task.Settings, task.Ask = status.Settings, run.ask
		run.publish()
		run.log()
		result, err = r.Delegate.Run(ctx, task, run.handle)
	}
	if r.StoreFiles {
		result.Files = r.storeFiles(saveCtx, turn, result.Files)
	}
	run.end(ctx, result, err)
}

func (r Runner) storeFiles(ctx context.Context, turn Turn, files []session.DelegationFile) []session.DelegationFile {
	files = slices.Clone(files)
	for i, f := range files {
		stored, err := r.Workspaces.Store(ctx, turn.SessionID, turn.ID, f.Path)
		if err != nil {
			slog.Error("store workspace file", "session", turn.SessionID, "error", err)
			continue
		}
		files[i].StoredPath = stored
	}
	return files
}

// saveMessage は応答を履歴に加える。同じIDの発言があれば置き換える。
func (r Runner) saveMessage(ctx context.Context, sessionID string, m session.Message) error {
	_, err := r.Sessions.Update(ctx, sessionID, func(conversation *session.Session) {
		conversation.Put(m, time.Now())
	})
	return err
}

// task は、認められた範囲の会話と添付から、Claudeへの依頼を組み立てる。historyの末尾は依頼した発言。
func (r Runner) task(ctx context.Context, conversation *session.Session, history []session.Message, message *session.Message, ok Consent) claude.Task {
	d, sessionID := message.Delegation, conversation.ID
	request := history[len(history)-1]
	task := claude.Task{SessionID: sessionID, Repository: conversation.Repository}

	// 前にClaudeに任せていれば、その会話の続きとして頼む。送るのは、その後の発言だけで済む。
	earlier := history[:len(history)-1]
	if i, id := lastClaudeSession(earlier); r.Delegate.CanResume(ctx, id) {
		task.Resume, earlier = id, earlier[i+1:]
	}
	if ok.Resume && r.Delegate.CanResume(ctx, d.ClaudeSessionID) {
		task.Resume = d.ClaudeSessionID
		task.Prompt = "中断した作業の続きを進めてください。"
		if !r.Workspaces.Exists(sessionID) {
			task.Inputs, _ = r.inputs(sessionID, request.Attachments, ok)
		}
		return task
	}

	d.Sent = []string{sentMessage}
	var prompt strings.Builder
	if ok.History && len(earlier) > 0 {
		d.Sent = append(d.Sent, sentHistory)
		prompt.WriteString("これまでの会話:\n\n")
		for _, m := range earlier {
			if m.Content != "" {
				fmt.Fprintf(&prompt, "%s: %s\n\n", map[session.Role]string{session.RoleUser: "利用者", session.RoleAssistant: "別のアシスタント"}[m.Role], m.Content)
			}
		}
		prompt.WriteString("ここからが今回の依頼です。\n\n")
	}
	var names []string
	task.Inputs, names = r.inputs(sessionID, request.Attachments, ok)
	if len(names) > 0 {
		d.Sent = append(d.Sent, names...)
		prompt.WriteString("添付ファイル（/work に置いてあります）: " + strings.Join(names, "、") + "\n\n")
	}
	if claude.CommandName(request.Content) != "" {
		// コマンドは、発言の先頭にないと動かない。
		task.Context, task.Prompt = prompt.String(), strings.TrimSpace(request.Content)
		return task
	}
	if strings.TrimSpace(request.Content) == "" {
		prompt.WriteString("添付したファイルの内容を確認して、要点を教えてください。")
	} else {
		prompt.WriteString(request.Content)
	}
	task.Prompt = prompt.String()
	return task
}

// inputs は、渡すことを認められた添付と、その名前を返す。
func (r Runner) inputs(sessionID string, attachments []session.Attachment, ok Consent) (inputs []claude.Input, names []string) {
	for _, a := range attachments {
		if !ok.AllAttachments && !slices.Contains(ok.Attachments, a.ID) {
			continue
		}
		names = append(names, a.Name)
		inputs = append(inputs, claude.Input{Name: a.Name, Open: func() (io.ReadCloser, error) {
			return r.Attachments.Open(context.Background(), sessionID, a.ID)
		}})
	}
	return inputs, names
}

// turnRun は、1回の作業の経過を発言に反映する。
// 許可の求めは作業とは別のゴルーチンから届くため、messageはmuで守る。
type turnRun struct {
	Runner
	turn         Turn
	host         Host
	conversation *session.Session
	command      string // 頼まれたスラッシュコマンドの名前。なければ空

	mu      sync.Mutex
	message session.Message
	version int
	ended   bool       // 以後は、発言に触れない
	asking  sync.Mutex // 一度に1つだけ尋ねる
}

// publish は、いまの状態を届ける。発言はこの後も書き換えるので、写しを渡す。
func (run *turnRun) publish() {
	m := run.message
	d := *m.Delegation
	d.Steps, d.Files, d.Hosts = slices.Clone(d.Steps), slices.Clone(d.Files), slices.Clone(d.Hosts)
	m.Delegation = &d
	run.host.Publish(Snapshot{Version: run.version, Message: m})
}

func (run *turnRun) log() {
	writeLog(run.Log, run.conversation.Summary, run.message.Delegation)
}

func writeLog(log *claude.Log, s session.Summary, d *session.Delegation) {
	entry := claude.LogEntry{
		ID: d.ID, SessionID: s.ID, SessionTitle: s.Title,
		Sent: d.Sent, Model: d.Model, Hosts: d.Hosts, StartedAt: d.StartedAt, DurationMS: d.DurationMS, Status: d.Status,
	}
	if err := log.Append(entry); err != nil {
		slog.Error("write delegation log", "error", err)
	}
}

func (run *turnRun) handle(e claude.Event) {
	run.mu.Lock()
	defer run.mu.Unlock()
	d := run.message.Delegation
	switch {
	case e.Text != "":
		run.message.Content += e.Text
		run.publish()
		return
	case e.Step != nil:
		i := slices.IndexFunc(d.Steps, func(s session.DelegationStep) bool { return s.ID == e.Step.ID })
		if i >= 0 {
			d.Steps[i] = *e.Step
			break
		}
		d.Steps = append(d.Steps, *e.Step)
		run.message.Content = "" // 作業の合間のつぶやきは残さず、最後の返答だけを見せる
	case e.ClaudeSessionID != "":
		d.Model, d.ClaudeSessionID = e.Model, e.ClaudeSessionID
		// アプリが途中で落ちても続きを頼めるように、ここで保存しておく。
		if err := run.saveMessage(context.Background(), run.conversation.ID, run.message); err != nil {
			slog.Error("save delegation", "session", run.conversation.ID, "error", err)
		}
	}
	run.version++
	run.publish()
}

// saveTree は、作業フォルダーの名前を会話に記録する。アプリを起動し直しても、同じ場所で続けられる。
func (run *turnRun) saveTree(ctx context.Context, tree string) {
	_, err := run.Sessions.Update(ctx, run.conversation.ID, func(s *session.Session) {
		if s.Repository != nil {
			s.Repository.Tree = tree
		}
	})
	if err != nil {
		slog.Error("save worktree name", "session", run.conversation.ID, "error", err)
	}
}

// ask は接続の許可を利用者に尋ね、返事を待つ。
func (run *turnRun) ask(ctx context.Context, group claude.HostGroup) bool {
	run.asking.Lock()
	defer run.asking.Unlock()
	if ctx.Err() != nil {
		return false
	}
	request := session.AccessRequest{
		ID: session.NewDelegationID(), GroupID: group.ID, Kind: string(group.Kind), Label: group.Label, Hosts: group.Hosts, Detail: group.Detail,
	}
	defer run.update(func(d *session.Delegation) {
		if d.Status == session.DelegationWaiting {
			d.Status = session.DelegationRunning
		}
		d.Access = nil
	})
	return run.host.Ask(ctx, request, func() {
		run.update(func(d *session.Delegation) { d.Status, d.Access = session.DelegationWaiting, &request })
	})
}

func (run *turnRun) update(fn func(*session.Delegation)) {
	run.mu.Lock()
	defer run.mu.Unlock()
	if run.ended {
		return
	}
	fn(run.message.Delegation)
	run.version++
	run.publish()
}

// end は結果を発言に反映し、保存する。
func (run *turnRun) end(ctx context.Context, result claude.Result, err error) {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.ended = true
	if errors.Is(context.Cause(ctx), errSuperseded) {
		return
	}
	saveCtx := context.WithoutCancel(ctx)
	d := run.message.Delegation
	d.Files, d.Hosts = mergeFiles(d.Files, result.Files), mergeHosts(d.Hosts, result.Hosts)
	d.DurationMS += time.Since(run.turn.RequestedAt).Milliseconds()
	if result.Repository != nil {
		d.Repository = result.Repository
	}
	if result.Tree != "" && result.Tree != run.conversation.Repository.Tree {
		run.saveTree(saveCtx, result.Tree)
	}
	switch {
	case err == nil:
		interrupt(d, session.DelegationDone)
		if result.Reply != "" {
			run.message.Content = result.Reply
		} else if run.command != "" && run.message.Content == "" {
			run.message.Content = "`/" + run.command + "` を実行しました。" // 「/compact」のように、何も答えないもの
		}
	case ctx.Err() != nil:
		interrupt(d, session.DelegationStopped)
	case errors.Is(err, claude.ErrNotReady):
		interrupt(d, session.DelegationSetup)
	default:
		if reason, known := failure(err); !known {
			slog.Error("delegate to claude", "session", run.conversation.ID, "error", err, "shown", reason)
		}
		fail(&run.message, err)
	}
	run.log()
	run.version++
	run.publish()
	if err := run.saveMessage(saveCtx, run.conversation.ID, run.message); err != nil {
		slog.Error("save reply", "session", run.conversation.ID, "error", err)
	}
}

// interrupt は作業を終えた状態にする。途中の手順は、作業が終わったときだけ、できたものとして扱う。
func interrupt(d *session.Delegation, status session.DelegationStatus) {
	d.Status, d.Access = status, nil
	step := session.StepFailed
	if status == session.DelegationDone {
		step = session.StepDone
	}
	for i := range d.Steps {
		if d.Steps[i].Status == session.StepRunning {
			d.Steps[i].Status = step
		}
	}
}

func fail(m *session.Message, err error) {
	interrupt(m.Delegation, session.DelegationFailed)
	m.Delegation.Error, _ = failure(err)
}

// failure は、利用者に見せる失敗の理由を返す。knownがfalseなら、詳しい原因は記録で確かめる。
func failure(err error) (reason string, known bool) {
	if taskErr, ok := errors.AsType[*claude.TaskError](err); ok {
		return taskErr.Message, true
	}
	switch {
	case errors.Is(err, claude.ErrRepository):
		return "リポジトリが見つかりません。移動したか、削除された可能性があります。", true
	case errors.Is(err, errSessionBusy):
		return "この会話では、別の作業が進んでいます。", true
	case errors.Is(err, errWorkerBusy):
		return "別の会話の作業が進んでいます。終わってから、もう一度お試しください。", true
	}
	return "作業が途中で止まりました。", false
}

// mergeFiles は、再開する前に作ったファイルに、今回変わったファイルを重ねる。
func mergeFiles(before, changed []session.DelegationFile) []session.DelegationFile {
	files := slices.DeleteFunc(slices.Clone(before), func(old session.DelegationFile) bool {
		return slices.ContainsFunc(changed, func(f session.DelegationFile) bool { return f.Path == old.Path })
	})
	files = append(files, changed...)
	slices.SortFunc(files, func(a, b session.DelegationFile) int { return strings.Compare(a.Path, b.Path) })
	return files
}

func mergeHosts(before, added []string) []string {
	hosts := slices.Clone(before)
	for _, host := range added {
		if !slices.Contains(hosts, host) {
			hosts = append(hosts, host)
		}
	}
	return hosts
}
