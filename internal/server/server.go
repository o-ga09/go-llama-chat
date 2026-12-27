// Package server はWeb UIの静的ファイルと、会話履歴・チャットのAPIを配信する。
package server

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/chat"
	"github.com/o-ga09/go-llama-chat/internal/claude"
	"github.com/o-ga09/go-llama-chat/internal/profile"
	"github.com/o-ga09/go-llama-chat/internal/session"
)

const maxRequestBytes = 1 << 20

// Config はサーバーが使う依存と設定。
type Config struct {
	Chat        *chat.Chat
	Sessions    session.Repository
	Attachments session.AttachmentStore
	Profiles    profile.Repository
	// StorageName は、画面に表示する保存先の名前。
	StorageName string
	// Notes は、求められたときに会話のノートを書き出す。いつも書き出す保存先ならnil。
	Notes session.NoteExporter
	// 以下は、Claudeへの委任に使う。
	Delegate       Delegate
	ClaudeSettings *claude.SettingsStore
	Log            *claude.Log
	Workspaces     *claude.Workspaces
	// Static はビルド済みUI（index.htmlを含む）のルート。
	Static fs.FS
	// GoogleClientID を設定すると、画面からGoogleアカウントの名前とアイコンを取り込める。
	GoogleClientID string
}

type server struct {
	Config
}

// New はWeb UIとAPIのハンドラを組み立てる。
func New(cfg Config) http.Handler {
	s := &server{Config: cfg}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/model", s.getModel)
	mux.HandleFunc("GET /api/storage", s.getStorage)
	mux.HandleFunc("GET /api/sessions", s.listSessions)
	mux.HandleFunc("POST /api/sessions", s.createSession)
	mux.HandleFunc("GET /api/sessions/{id}", s.getSession)
	mux.HandleFunc("PATCH /api/sessions/{id}", s.updateSession)
	mux.HandleFunc("POST /api/sessions/{id}/note", s.exportNote)
	mux.HandleFunc("POST /api/sessions/{id}/attachments", s.uploadAttachment)
	mux.HandleFunc("GET /api/sessions/{id}/attachments/{attachmentID}", s.getAttachment)
	mux.HandleFunc("GET /api/sessions/{id}/files/{path...}", s.getWorkspaceFile)
	mux.HandleFunc("POST /api/sessions/{id}/stop", s.stopDelegation)
	mux.HandleFunc("POST /api/sessions/{id}/access/{accessID}", s.answerAccess)
	mux.HandleFunc("GET /api/sessions/{id}/messages/{messageID}/stream", s.followDelegation)
	mux.HandleFunc("POST /api/sessions/{id}/messages/{messageID}/delegation", s.answerDelegation)
	mux.HandleFunc("POST /api/sessions/{id}/messages/{messageID}/files", s.saveWorkspaceFiles)
	mux.HandleFunc("POST /api/sessions/{id}/messages/{messageID}/repository", s.importRepository)
	mux.HandleFunc("POST /api/chat", s.sendMessage)
	mux.HandleFunc("GET /api/delegations", s.listDelegations)
	mux.HandleFunc("GET /api/repositories", s.listRepositories)
	mux.HandleFunc("GET /api/claude", s.getClaude)
	mux.HandleFunc("GET /api/claude/commands", s.listCommands)
	mux.HandleFunc("POST /api/claude/warm", s.warmClaude)
	mux.HandleFunc("POST /api/claude/environment", s.prepareClaude)
	mux.HandleFunc("PUT /api/claude/settings", s.putClaudeSettings)
	mux.HandleFunc("GET /api/claude/extensions", s.listExtensions)
	mux.HandleFunc("POST /api/claude/extensions", s.createExtension)
	mux.HandleFunc("POST /api/claude/extensions/read", s.readExtension)
	mux.HandleFunc("PUT /api/claude/extensions/{kind}/{name}", s.updateExtension)
	mux.HandleFunc("DELETE /api/claude/extensions/{kind}/{name}", s.deleteExtension)
	mux.HandleFunc("POST /api/claude/login", s.loginClaude)
	mux.HandleFunc("POST /api/claude/login/code", s.submitLoginCode)
	mux.HandleFunc("DELETE /api/claude/login", s.logoutClaude)
	mux.HandleFunc("GET /api/profile", s.getProfile)
	mux.HandleFunc("PUT /api/profile/icons/{owner}", s.putIcon)
	mux.HandleFunc("DELETE /api/profile/icons/{owner}", s.deleteIcon)
	mux.HandleFunc("PUT /api/profile/google", s.putGoogleAccount)
	mux.HandleFunc("DELETE /api/profile/google", s.deleteGoogleAccount)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})
	mux.Handle("/", http.FileServerFS(s.Static))

	// 認証がないため、他サイトのページからローカルのAPIを操作されるのを防ぐ。
	return http.NewCrossOriginProtection().Handler(mux)
}

// getModel は手元のモデルの名前を返す。モデルがなければ空にする。
func (s *server) getModel(w http.ResponseWriter, _ *http.Request) {
	name := ""
	if s.Chat.Generator != nil {
		name = s.Chat.Generator.ModelName()
	}
	writeJSON(w, http.StatusOK, map[string]string{"name": name})
}

func (s *server) getStorage(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, struct {
		Name string `json:"name"`
		// ExportsNotes がtrueなら、画面にノートを書き出すボタンを出す。
		ExportsNotes bool `json:"exportsNotes"`
	}{s.StorageName, s.Notes != nil})
}

// exportNote は、会話をObsidianで読めるノートとして保存先に書き出す。
func (s *server) exportNote(w http.ResponseWriter, r *http.Request) {
	if s.Notes == nil {
		writeError(w, http.StatusNotFound, "notes are always up to date in this storage")
		return
	}
	location, err := s.Notes.ExportNote(r.Context(), r.PathValue("id"))
	if err != nil {
		writeRepositoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"location": location})
}

func (s *server) listSessions(w http.ResponseWriter, r *http.Request) {
	summaries, err := s.Sessions.List(r.Context())
	if err != nil {
		writeRepositoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, summaries)
}

func (s *server) createSession(w http.ResponseWriter, r *http.Request) {
	created := session.New(time.Now())
	if err := s.Sessions.Create(r.Context(), created); err != nil {
		writeRepositoryError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *server) getSession(w http.ResponseWriter, r *http.Request) {
	found, err := s.Chat.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeRepositoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, found)
}

func (s *server) updateSession(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Pinned *bool `json:"pinned"`
	}
	if err := decodeJSON(w, r, &req); err != nil || req.Pinned == nil {
		writeError(w, http.StatusBadRequest, "pinned must be a boolean")
		return
	}
	updated, err := s.Sessions.Update(r.Context(), r.PathValue("id"), func(s *session.Session) {
		s.Pinned = *req.Pinned
	})
	if err != nil {
		writeRepositoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated.Summary)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBytes)).Decode(v)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("write response", "error", err)
	}
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func writeRepositoryError(w http.ResponseWriter, err error) {
	if errors.Is(err, session.ErrNotFound) {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	slog.Error("session repository", "error", err)
	writeError(w, http.StatusInternalServerError, "internal server error")
}
