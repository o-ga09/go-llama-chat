package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path"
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
	Prepare()
	Login(ctx context.Context, method claude.LoginMethod) (string, error)
	// SubmitLoginCode は、認証の後に表示されたコードを渡し、ログインが終わるまで待つ。
	SubmitLoginCode(ctx context.Context, code string) error
	Logout(ctx context.Context) error
	Run(ctx context.Context, task claude.Task, emit func(claude.Event)) (claude.Result, error)
	// Warm は、次の発言に備えて作業環境を起動しておく。
	Warm(ctx context.Context, sessionID, resume string, repository *session.CodeRepository) error
	Repositories() []claude.LocalRepository
	ValidateRepository(r session.CodeRepository) error
	// CanImport は、手元に取り込めるコミットがあるかを返す。
	CanImport(sessionID string, r session.CodeRepository) bool
	ImportBranches(ctx context.Context, sessionID string, r session.CodeRepository) ([]string, error)
}

const (
	sentMessage = "メッセージ"
	sentHistory = "これまでの会話"
)

// plainTextExtensions は、ブラウザで文字として開いてよいファイル。HTMLなども中身を見せるだけにする。
var plainTextExtensions = []string{
	".md", ".txt", ".csv", ".tsv", ".json", ".yaml", ".yml", ".toml", ".xml", ".log", ".sql",
	".py", ".go", ".js", ".ts", ".tsx", ".jsx", ".sh", ".rb", ".rs", ".java", ".c", ".h", ".css",
}

// decide は、発言への応答をどう進めるかを決める。手元のモデルで答えるならnilを返す。
func (s *server) decide(ctx context.Context, target string, message session.Message) *session.Delegation {
	if target != targetClaude && target != targetAuto {
		return nil
	}
	status, err := s.Delegate.Status(ctx)
	if err != nil {
		slog.Error("claude status", "error", err)
		if target != targetClaude {
			return nil
		}
	}
	d := &session.Delegation{ID: session.NewDelegationID(), Status: session.DelegationRunning}
	if target == targetAuto {
		// 準備ができるまでは、添付のように確実に必要なときだけ案内する。
		if !status.Settings.Suggest || !status.Ready() && len(message.Attachments) == 0 {
			return nil
		}
		d.Reason, err = claude.Judge(ctx, s.Generator, message)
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

type delegationRequest struct {
	// Action は start、resume、decline のいずれか。
	Action string `json:"action"`
	// Attachments は、送ってよい添付のID。
	Attachments []string `json:"attachments"`
	// History は、これまでの会話も送ってよいか。
	History bool `json:"history"`
}

// answerDelegation は、提案への返事を受けて、同じ発言の中で応答を続ける。
func (s *server) answerDelegation(w http.ResponseWriter, r *http.Request) {
	var req delegationRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	conversation, err := s.Sessions.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeRepositoryError(w, err)
		return
	}
	s.refresh(conversation)
	last := len(conversation.Messages) - 1
	if last < 1 || conversation.Messages[last].ID != r.PathValue("messageID") || !s.canAnswer(req.Action, conversation.Messages[last].Delegation) {
		writeError(w, http.StatusConflict, "the delegation can no longer be answered")
		return
	}
	message := conversation.Messages[last]
	history := conversation.Messages[:last]

	if req.Action == "decline" {
		message.Delegation, message.Content = nil, ""
		s.replyLocally(w, r, conversation.ID, history, message)
		return
	}
	d := message.Delegation
	d.Status, d.Error = session.DelegationRunning, ""
	s.replyWithClaude(w, r, conversation, history, message, consent{
		history: req.History || req.Action == "resume",
		attachment: func(id string) bool {
			return req.Action == "resume" || slices.Contains(req.Attachments, id)
		},
		resume: req.Action == "resume",
	})
}

func (s *server) canAnswer(action string, d *session.Delegation) bool {
	if d == nil {
		return false
	}
	switch action {
	case "start":
		return d.Status == session.DelegationProposed || d.Status == session.DelegationSetup
	case "resume":
		return d.Status == session.DelegationFailed || d.Status == session.DelegationStopped
	case "decline":
		return s.Generator != nil && d.Status != session.DelegationDone && !d.Active()
	}
	return false
}

// consent は、利用者が送ることを認めた範囲。
type consent struct {
	history    bool
	attachment func(id string) bool
	resume     bool
}

func everything() consent {
	return consent{history: true, attachment: func(string) bool { return true }}
}

// replyWithClaude はClaudeに任せ、経過を流しながら message に記録する。historyの末尾は依頼した発言。
func (s *server) replyWithClaude(w http.ResponseWriter, r *http.Request, conversation *session.Session, history []session.Message, message session.Message, ok consent) {
	status, err := s.Delegate.Status(r.Context())
	if err != nil {
		slog.Error("claude status", "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	stream := newUIMessageStream(w)
	stream.start()
	if !status.Ready() {
		message.Delegation.Status = session.DelegationSetup
		s.finishReply(r, stream, conversation.ID, message, nil)
		return
	}

	s.live.Store(message.ID, true)
	defer s.live.Delete(message.ID)
	run := &delegationRun{server: s, conversation: conversation, stream: stream, message: message, startedAt: time.Now()}
	task := s.task(conversation, history, &run.message, ok)
	task.Settings, task.Ask = status.Settings, run.ask
	run.begin()
	result, runErr := s.Delegate.Run(r.Context(), task, run.handle)
	message = run.end(r.Context(), result, runErr)
	s.finishReply(r, stream, conversation.ID, message, nil)
}

// task は、認められた範囲の会話と添付から、Claudeへの依頼を組み立てる。
func (s *server) task(conversation *session.Session, history []session.Message, message *session.Message, ok consent) claude.Task {
	d, sessionID := message.Delegation, conversation.ID
	request := history[len(history)-1]
	task := claude.Task{SessionID: sessionID, Repository: conversation.Repository}

	// 前にClaudeに任せていれば、その会話の続きとして頼む。送るのは、その後の発言だけで済む。
	earlier := history[:len(history)-1]
	if i, id := lastClaudeSession(earlier); id != "" {
		task.Resume, earlier = id, earlier[i+1:]
	}
	hasFiles := s.Workspaces.Exists(sessionID)
	if ok.resume && d.ClaudeSessionID != "" {
		task.Resume = d.ClaudeSessionID
		task.Prompt = "中断した作業の続きを進めてください。"
		if !hasFiles {
			task.Inputs, _ = s.inputs(sessionID, request.Attachments, ok)
		}
		return task
	}

	d.Sent = []string{sentMessage}
	var prompt strings.Builder
	if ok.history && len(earlier) > 0 {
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
	task.Inputs, names = s.inputs(sessionID, request.Attachments, ok)
	if len(names) > 0 {
		d.Sent = append(d.Sent, names...)
		prompt.WriteString("添付ファイル（/work に置いてあります）: " + strings.Join(names, "、") + "\n\n")
	}
	if strings.TrimSpace(request.Content) == "" {
		prompt.WriteString("添付したファイルの内容を確認して、要点を教えてください。")
	} else {
		prompt.WriteString(request.Content)
	}
	task.Prompt = prompt.String()
	return task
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

// inputs は、渡すことを認められた添付と、その名前を返す。
func (s *server) inputs(sessionID string, attachments []session.Attachment, ok consent) (inputs []claude.Input, names []string) {
	for _, a := range attachments {
		if !ok.attachment(a.ID) {
			continue
		}
		names = append(names, a.Name)
		inputs = append(inputs, claude.Input{Name: a.Name, Open: func() (io.ReadCloser, error) {
			return s.Attachments.Open(context.Background(), sessionID, a.ID)
		}})
	}
	return inputs, names
}

// delegationRun は、1回の作業の経過を画面と履歴に反映する。
// 許可の求めは作業とは別のゴルーチンから届くため、messageとstreamはmuで守る。
type delegationRun struct {
	*server
	conversation *session.Session
	stream       *uiMessageStream
	startedAt    time.Time

	mu      sync.Mutex
	message session.Message
	ended   bool       // 以後は、画面にも発言にも触れない
	asking  sync.Mutex // 一度に1つだけ尋ねる
}

func (run *delegationRun) begin() {
	d := run.message.Delegation
	if d.StartedAt.IsZero() { // 続きから再開したときは、最初の時刻と経過を残す
		d.StartedAt = run.startedAt
	}
	run.message.Content = ""
	run.log()
}

func (run *delegationRun) log() {
	d := run.message.Delegation
	entry := claude.LogEntry{
		ID: d.ID, SessionID: run.conversation.ID, SessionTitle: run.conversation.Title,
		Sent: d.Sent, Model: d.Model, Hosts: d.Hosts, StartedAt: d.StartedAt, DurationMS: d.DurationMS, Status: d.Status,
	}
	if err := run.Log.Append(entry); err != nil {
		slog.Error("write delegation log", "error", err)
	}
}

func (run *delegationRun) handle(e claude.Event) {
	run.mu.Lock()
	defer run.mu.Unlock()
	d := run.message.Delegation
	switch {
	case e.Text != "":
		run.message.Content += e.Text
		run.stream.delta(e.Text)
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
		run.save()
	}
	run.stream.message(run.message)
}

func (run *delegationRun) save() {
	if err := run.saveMessage(context.Background(), run.conversation.ID, run.message); err != nil {
		slog.Error("save delegation", "session", run.conversation.ID, "error", err)
	}
}

// saveTree は、作業フォルダーの名前を会話に記録する。アプリを起動し直しても、同じ場所で続けられる。
func (run *delegationRun) saveTree(tree string) {
	_, err := run.Sessions.Update(context.Background(), run.conversation.ID, func(s *session.Session) {
		if s.Repository != nil {
			s.Repository.Tree = tree
		}
	})
	if err != nil {
		slog.Error("save worktree name", "session", run.conversation.ID, "error", err)
	}
}

// ask は接続の許可を画面で尋ね、返事を待つ。
func (run *delegationRun) ask(ctx context.Context, group claude.HostGroup) bool {
	run.asking.Lock()
	defer run.asking.Unlock()
	if ctx.Err() != nil {
		return false
	}
	id, answer := run.access.open(group)
	defer run.access.close(id)
	run.update(func(d *session.Delegation) {
		d.Status = session.DelegationWaiting
		d.Access = &session.AccessRequest{ID: id, Kind: string(group.Kind), Label: group.Label, Hosts: group.Hosts, Detail: group.Detail}
	})
	defer run.update(func(d *session.Delegation) {
		if d.Status == session.DelegationWaiting {
			d.Status = session.DelegationRunning
		}
		d.Access = nil
	})
	select {
	case ok := <-answer:
		return ok
	case <-ctx.Done():
		return false
	}
}

func (run *delegationRun) update(fn func(*session.Delegation)) {
	run.mu.Lock()
	defer run.mu.Unlock()
	if run.ended {
		return
	}
	fn(run.message.Delegation)
	run.stream.message(run.message)
}

// end は結果を反映し、保存する発言を返す。
func (run *delegationRun) end(ctx context.Context, result claude.Result, err error) session.Message {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.ended = true
	d := run.message.Delegation
	d.Files, d.Hosts, d.Access = mergeFiles(d.Files, result.Files), mergeHosts(d.Hosts, result.Hosts), nil
	d.DurationMS += time.Since(run.startedAt).Milliseconds()
	if result.Repository != nil {
		d.Repository = result.Repository
	}
	if result.Tree != "" && result.Tree != run.conversation.Repository.Tree {
		run.saveTree(result.Tree)
	}
	unfinished := session.StepFailed
	taskErr, isTaskErr := errors.AsType[*claude.TaskError](err)
	switch {
	case err == nil:
		d.Status, unfinished = session.DelegationDone, session.StepDone
		if result.Reply != "" {
			run.message.Content = result.Reply
		}
	case ctx.Err() != nil:
		d.Status = session.DelegationStopped
	case isTaskErr:
		d.Status, d.Error = session.DelegationFailed, taskErr.Message
	case errors.Is(err, claude.ErrRepository):
		d.Status, d.Error = session.DelegationFailed, "リポジトリが見つかりません。移動したか、削除された可能性があります。"
	case errors.Is(err, claude.ErrBusy):
		d.Status, d.Error = session.DelegationFailed, "この会話では、別の作業が進んでいます。"
	default:
		slog.Error("delegate to claude", "session", run.conversation.ID, "error", err)
		d.Status, d.Error = session.DelegationFailed, "作業が途中で止まりました。"
	}
	for i := range d.Steps {
		if d.Steps[i].Status == session.StepRunning {
			d.Steps[i].Status = unfinished
		}
	}
	run.log()
	return run.message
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

// accessRequests は、返事を待っている接続の許可。
type accessRequests struct {
	mu      sync.Mutex
	pending map[string]pendingAccess
}

type pendingAccess struct {
	group  claude.HostGroup
	answer chan bool
}

func (a *accessRequests) open(group claude.HostGroup) (id string, answer <-chan bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pending == nil {
		a.pending = map[string]pendingAccess{}
	}
	id = session.NewDelegationID()
	p := pendingAccess{group: group, answer: make(chan bool, 1)}
	a.pending[id] = p
	return id, p.answer
}

func (a *accessRequests) close(id string) (pendingAccess, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, ok := a.pending[id]
	delete(a.pending, id)
	return p, ok
}

func (s *server) answerAccess(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Allow    bool `json:"allow"`
		Remember bool `json:"remember"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	p, ok := s.access.close(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "access request not found")
		return
	}
	p.answer <- req.Allow
	if req.Allow && req.Remember {
		_, err := s.ClaudeSettings.Update(func(settings *claude.Settings) {
			if !slices.Contains(settings.AllowedHosts, p.group.ID) {
				settings.AllowedHosts = append(settings.AllowedHosts, p.group.ID)
			}
		})
		if err != nil {
			slog.Error("remember allowed host", "error", err)
			writeError(w, http.StatusInternalServerError, "internal server error")
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) listDelegations(w http.ResponseWriter, _ *http.Request) {
	entries, err := s.Log.List()
	if err != nil {
		slog.Error("delegation log", "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, entries)
}

// getWorkspaceFile は、まだ保存していないファイルを見せる。
func (s *server) getWorkspaceFile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("path")
	content, err := s.Workspaces.Open(r.PathValue("id"), name)
	if err != nil {
		writeWorkspaceError(w, err)
		return
	}
	defer func() { _ = content.Close() }()
	mediaType, disposition := claude.MediaType(name), "attachment"
	switch {
	case slices.Contains(plainTextExtensions, strings.ToLower(path.Ext(name))):
		mediaType, disposition = "text/plain; charset=utf-8", "inline"
	case slices.Contains(inlineMediaTypes, mediaType):
		disposition = "inline"
	}
	h := w.Header()
	h.Set("Content-Type", mediaType)
	h.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": path.Base(name)}))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store") // 続きの作業で書き換わることがある
	http.ServeContent(w, r, "", time.Time{}, content)
}

// saveWorkspaceFiles は、選んだファイルを会話と同じ保存先に残し、更新後の発言を返す。
func (s *server) saveWorkspaceFiles(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Paths []string `json:"paths"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	conversation, err := s.Sessions.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeRepositoryError(w, err)
		return
	}
	message := conversation.Message(r.PathValue("messageID"))
	if message == nil || message.Delegation == nil {
		writeError(w, http.StatusNotFound, "delegation not found")
		return
	}
	saved := map[string]string{}
	for _, f := range message.Delegation.Files {
		if f.SavedPath != "" || !slices.Contains(req.Paths, f.Path) {
			continue
		}
		target, err := s.Workspaces.Save(r.Context(), conversation.ID, conversation.Title, f.Path)
		if err != nil {
			writeWorkspaceError(w, err)
			return
		}
		saved[f.Path] = target
	}
	updated, err := s.Sessions.Update(r.Context(), conversation.ID, func(conversation *session.Session) {
		message := conversation.Message(message.ID)
		for i, f := range message.Delegation.Files {
			if target, ok := saved[f.Path]; ok {
				message.Delegation.Files[i].SavedPath = target
			}
		}
	})
	if err != nil {
		writeRepositoryError(w, err)
		return
	}
	s.refresh(updated)
	writeJSON(w, http.StatusOK, updated.Message(message.ID))
}

func (s *server) listRepositories(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.Delegate.Repositories())
}

// warmClaude は、宛先にClaudeを選んだときに呼ばれ、最初の発言を待たせないように準備する。
func (s *server) warmClaude(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SessionID  string                  `json:"sessionId"`
		Repository *session.CodeRepository `json:"repository"`
	}
	if err := decodeJSON(w, r, &req); err != nil || req.Repository != nil && s.Delegate.ValidateRepository(*req.Repository) != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Repository != nil {
		req.Repository.Tree = ""
	}
	resume, repository := "", req.Repository
	if req.SessionID != "" {
		conversation, err := s.Sessions.Get(r.Context(), req.SessionID)
		if err != nil {
			writeRepositoryError(w, err)
			return
		}
		_, resume = lastClaudeSession(conversation.Messages)
		if conversation.Repository != nil {
			repository = conversation.Repository
		}
	}
	if err := s.Delegate.Warm(r.Context(), req.SessionID, resume, repository); err != nil {
		slog.Warn("warm up claude", "error", err) // 発言したときに起動すればよい
	}
	w.WriteHeader(http.StatusAccepted)
}

// importRepository は、作業したブランチを手元のリポジトリに取り込み、更新後の発言を返す。
func (s *server) importRepository(w http.ResponseWriter, r *http.Request) {
	conversation, err := s.Sessions.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeRepositoryError(w, err)
		return
	}
	message := conversation.Message(r.PathValue("messageID"))
	if conversation.Repository == nil || message == nil || message.Delegation == nil || message.Delegation.Repository == nil {
		writeError(w, http.StatusNotFound, "delegation not found")
		return
	}
	branches, err := s.Delegate.ImportBranches(r.Context(), conversation.ID, *conversation.Repository)
	switch {
	case errors.Is(err, claude.ErrFileNotFound), errors.Is(err, claude.ErrRepository):
		writeError(w, http.StatusNotFound, "取り込めるコミットがありません")
		return
	case err != nil:
		slog.Error("import branches", "error", err)
		writeError(w, http.StatusInternalServerError, "リポジトリに取り込めませんでした")
		return
	}
	updated, err := s.Sessions.Update(r.Context(), conversation.ID, func(conversation *session.Session) {
		conversation.Message(message.ID).Delegation.Repository.Imported = branches
	})
	if err != nil {
		writeRepositoryError(w, err)
		return
	}
	s.refresh(updated)
	writeJSON(w, http.StatusOK, updated.Message(message.ID))
}

// refresh は、保存した後に変わる状態を反映する。
func (s *server) refresh(conversation *session.Session) {
	hasFiles := s.Workspaces.Exists(conversation.ID)
	for _, m := range conversation.Messages {
		d := m.Delegation
		if d == nil {
			continue
		}
		// 作業の途中でアプリが終了した。
		if _, running := s.live.Load(m.ID); !running && d.Active() {
			d.Status, d.Access = session.DelegationStopped, nil
			for i := range d.Steps {
				if d.Steps[i].Status == session.StepRunning {
					d.Steps[i].Status = session.StepFailed
				}
			}
		}
		for i := range d.Files {
			d.Files[i].Expired = !hasFiles
		}
		if d.Repository != nil && conversation.Repository != nil {
			d.Repository.Importable = d.Repository.Commits > 0 && s.Delegate.CanImport(conversation.ID, *conversation.Repository)
		}
	}
}

func writeWorkspaceError(w http.ResponseWriter, err error) {
	if errors.Is(err, claude.ErrFileNotFound) {
		writeError(w, http.StatusNotFound, "file not found")
		return
	}
	slog.Error("workspace", "error", err)
	writeError(w, http.StatusInternalServerError, "internal server error")
}

func (s *server) getClaude(w http.ResponseWriter, r *http.Request) {
	s.writeClaude(w, r, http.StatusOK)
}

func (s *server) writeClaude(w http.ResponseWriter, r *http.Request, code int) {
	status, err := s.Delegate.Status(r.Context())
	if err != nil {
		slog.Error("claude status", "error", err)
		writeError(w, http.StatusInternalServerError, "Claudeの状況を確認できませんでした")
		return
	}
	hosts := make([]claude.HostGroup, 0, len(status.Settings.AllowedHosts))
	for _, id := range status.Settings.AllowedHosts {
		hosts = append(hosts, claude.GroupByID(id))
	}
	writeJSON(w, code, struct {
		claude.Status
		AllowedHosts []claude.HostGroup `json:"allowedHosts"`
	}{status, hosts})
}

func (s *server) prepareClaude(w http.ResponseWriter, r *http.Request) {
	s.Delegate.Prepare()
	s.writeClaude(w, r, http.StatusAccepted)
}

func (s *server) putClaudeSettings(w http.ResponseWriter, r *http.Request) {
	var settings claude.Settings
	if err := decodeJSON(w, r, &settings); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if settings.AllowedHosts == nil {
		settings.AllowedHosts = []string{}
	}
	_, err := s.ClaudeSettings.Update(func(current *claude.Settings) { *current = settings })
	if errors.Is(err, claude.ErrInvalidSettings) {
		writeError(w, http.StatusBadRequest, "invalid settings")
		return
	}
	if err != nil {
		slog.Error("claude settings", "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	s.writeClaude(w, r, http.StatusOK)
}

func (s *server) loginClaude(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Method claude.LoginMethod `json:"method"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	page, err := s.Delegate.Login(r.Context(), req.Method)
	switch {
	case errors.Is(err, claude.ErrInvalidSettings):
		writeError(w, http.StatusBadRequest, "invalid login method")
	case errors.Is(err, claude.ErrNotReady):
		writeError(w, http.StatusConflict, "先に作業環境をダウンロードしてください")
	case err != nil:
		slog.Error("claude login", "error", err)
		writeError(w, http.StatusBadGateway, "ログインを始められませんでした。もう一度お試しください。")
	default:
		writeJSON(w, http.StatusOK, map[string]string{"url": page})
	}
}

func (s *server) submitLoginCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	err := s.Delegate.SubmitLoginCode(r.Context(), req.Code)
	switch {
	case errors.Is(err, claude.ErrInvalidLoginCode):
		writeError(w, http.StatusBadRequest, "コードが途中で切れています。「#」の後ろも含めて、すべてコピーしてください。")
	case errors.Is(err, claude.ErrNotLoggingIn):
		writeError(w, http.StatusConflict, "ログインの受け付けが終わっています。もう一度ログインしてください。")
	case errors.Is(err, claude.ErrLoginRejected):
		writeError(w, http.StatusUnprocessableEntity, "ログインできませんでした。コードの期限が切れたか、前のログインのものかもしれません。もう一度ログインしてください。")
	case err != nil:
		slog.Error("claude login", "error", err)
		writeError(w, http.StatusBadGateway, "ログインできませんでした。もう一度ログインしてください。")
	default:
		s.writeClaude(w, r, http.StatusOK)
	}
}

func (s *server) logoutClaude(w http.ResponseWriter, r *http.Request) {
	if err := s.Delegate.Logout(r.Context()); err != nil {
		slog.Error("claude logout", "error", err)
		writeError(w, http.StatusInternalServerError, "ログアウトできませんでした")
		return
	}
	s.writeClaude(w, r, http.StatusOK)
}
