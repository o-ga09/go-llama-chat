package server

import (
	"context"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/chat"
	"github.com/o-ga09/go-llama-chat/internal/claude"
	"github.com/o-ga09/go-llama-chat/internal/session"
)

// Delegate はClaudeのログインと、手元のリポジトリを扱う。*claude.Client が実装する。
type Delegate interface {
	Status(ctx context.Context) (claude.Status, error)
	Prepare()
	Login(ctx context.Context, method claude.LoginMethod) (string, error)
	// SubmitLoginCode は、認証の後に表示されたコードを渡し、ログインが終わるまで待つ。
	SubmitLoginCode(ctx context.Context, code string) error
	Logout(ctx context.Context) error
	Repositories() []claude.LocalRepository
	// Commands は、使えるスラッシュコマンドを返す。作業環境は起動しない。
	Commands(ctx context.Context, r *session.CodeRepository) (claude.CommandList, error)
	// Extensions は、画面から登録したスキルなどと、普段の設定から写すものを返す。
	Extensions(ctx context.Context) (claude.ExtensionList, error)
	CreateExtension(ctx context.Context, e claude.Extension) error
	UpdateExtension(ctx context.Context, name string, e claude.Extension) error
	DeleteExtension(ctx context.Context, kind claude.ExtensionKind, name string) error
	ImportBranches(ctx context.Context, sessionID string, r session.CodeRepository) ([]string, error)
}

// plainTextExtensions は、ブラウザで文字として開いてよいファイル。HTMLなども中身を見せるだけにする。
var plainTextExtensions = []string{
	".md", ".txt", ".csv", ".tsv", ".json", ".yaml", ".yml", ".toml", ".xml", ".log", ".sql",
	".py", ".go", ".js", ".ts", ".tsx", ".jsx", ".sh", ".rb", ".rs", ".java", ".c", ".h", ".css",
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
	reply, err := s.Chat.Answer(r.Context(), r.PathValue("id"), r.PathValue("messageID"), chat.Answer{
		Action: req.Action, Attachments: req.Attachments, History: req.History,
	})
	switch {
	case errors.Is(err, chat.ErrConflict):
		writeError(w, http.StatusConflict, err.Error())
	case err != nil:
		writeRepositoryError(w, err)
	default:
		streamReply(w, r, reply)
	}
}

// followDelegation は、画面を開き直したときや接続が切れたときに、進んでいる作業の続きを流す。
func (s *server) followDelegation(w http.ResponseWriter, r *http.Request) {
	id, messageID := r.PathValue("id"), r.PathValue("messageID")
	conversation, err := s.Sessions.Get(r.Context(), id)
	if err != nil {
		writeRepositoryError(w, err)
		return
	}
	if m := conversation.Message(messageID); m == nil || m.Delegation == nil {
		writeError(w, http.StatusNotFound, "delegation not found")
		return
	}
	streamReply(w, r, func(ctx context.Context, out chat.Output) error { return s.Chat.Follow(ctx, id, messageID, out) })
}

// stopDelegation は、Claudeの作業を止める。接続を切っただけでは止まらない。
func (s *server) stopDelegation(w http.ResponseWriter, r *http.Request) {
	err := s.Chat.Stop(r.Context(), r.PathValue("id"))
	if err != nil && !errors.Is(err, chat.ErrNotRunning) { // 止める前に終わっていてもよい
		slog.Error("stop delegation", "error", err)
		writeError(w, http.StatusInternalServerError, "作業を止められませんでした")
		return
	}
	w.WriteHeader(http.StatusAccepted)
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
	err := s.Chat.AnswerAccess(r.Context(), r.PathValue("id"), r.PathValue("accessID"), req.Allow, req.Remember)
	switch {
	case errors.Is(err, chat.ErrNoRequest):
		writeError(w, http.StatusNotFound, err.Error())
	case err != nil:
		slog.Error("answer access request", "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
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
	conversation, err := s.Sessions.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeRepositoryError(w, err)
		return
	}
	content, err := s.Workspaces.OpenFile(r.Context(), conversation.ID, latestFile(conversation, name))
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

// latestFile は、最後に作られたか書き換えられたときの記録を返す。
func latestFile(conversation *session.Session, name string) session.DelegationFile {
	for _, m := range slices.Backward(conversation.Messages) {
		if m.Delegation == nil {
			continue
		}
		for _, f := range m.Delegation.Files {
			if f.Path == name {
				return f
			}
		}
	}
	return session.DelegationFile{Path: name}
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
		target, err := s.Workspaces.Save(r.Context(), conversation.ID, conversation.Title, f)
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
	s.Chat.Refresh(r.Context(), updated)
	writeJSON(w, http.StatusOK, updated.Message(message.ID))
}

func (s *server) listRepositories(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.Delegate.Repositories())
}

// listCommands は、入力の候補に見せるスラッシュコマンドを返す。
func (s *server) listCommands(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	var repository *session.CodeRepository
	if path, github := query.Get("path"), query.Get("github"); path != "" || github != "" {
		repository = &session.CodeRepository{Path: path, GitHub: github}
	}
	commands, err := s.Delegate.Commands(r.Context(), repository)
	if err != nil {
		slog.Error("claude commands", "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, commands)
}

// warmClaude は、宛先にClaudeを選んだときや、新しい会話を開いたときに呼ばれ、最初の発言を待たせないように準備する。
func (s *server) warmClaude(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SessionID  string                  `json:"sessionId"`
		Repository *session.CodeRepository `json:"repository"`
		// KeepCurrent なら、ほかの会話の作業環境を止めてまでは用意しない。
		KeepCurrent bool `json:"keepCurrent"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	err := s.Chat.Warm(r.Context(), req.SessionID, req.Repository, req.KeepCurrent)
	if errors.Is(err, claude.ErrRepository) {
		writeError(w, http.StatusBadRequest, "repository is not available")
		return
	}
	if err != nil {
		writeRepositoryError(w, err)
		return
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
	s.Chat.Refresh(r.Context(), updated)
	writeJSON(w, http.StatusOK, updated.Message(message.ID))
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
		s.Chat.Reset(r.Context())
		s.writeClaude(w, r, http.StatusOK)
	}
}

func (s *server) logoutClaude(w http.ResponseWriter, r *http.Request) {
	if err := s.Delegate.Logout(r.Context()); err != nil {
		slog.Error("claude logout", "error", err)
		writeError(w, http.StatusInternalServerError, "ログアウトできませんでした")
		return
	}
	s.Chat.Reset(r.Context())
	s.writeClaude(w, r, http.StatusOK)
}
