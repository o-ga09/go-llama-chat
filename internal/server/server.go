// Package server はWeb UIの静的ファイルと、会話履歴・チャットのAPIを配信する。
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"iter"
	"log/slog"
	"net/http"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

const maxRequestBytes = 1 << 20

// Generator は会話の続きを生成するLLM。
type Generator interface {
	// ModelName は画面に表示するモデル名を返す。
	ModelName() string
	// Generate は会話全体を受け取り、応答をトークン単位で順に返す。
	// エラーを返した時点で生成は終わる。ctxがキャンセルされたら速やかに終了すること。
	Generate(ctx context.Context, messages []session.Message) iter.Seq2[string, error]
}

type server struct {
	repo session.Repository
	gen  Generator
}

// New はWeb UIとAPIのハンドラを組み立てる。staticはビルド済みUI（index.htmlを含む）のルート。
func New(repo session.Repository, gen Generator, static fs.FS) http.Handler {
	s := &server{repo: repo, gen: gen}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/model", s.getModel)
	mux.HandleFunc("GET /api/sessions", s.listSessions)
	mux.HandleFunc("POST /api/sessions", s.createSession)
	mux.HandleFunc("GET /api/sessions/{id}", s.getSession)
	mux.HandleFunc("PATCH /api/sessions/{id}", s.updateSession)
	mux.HandleFunc("POST /api/chat", s.chat)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})
	mux.Handle("/", staticHandler(static))

	// 認証がないため、他サイトのページからローカルのAPIを操作されるのを防ぐ。
	return http.NewCrossOriginProtection().Handler(mux)
}

func staticHandler(static fs.FS) http.Handler {
	if _, err := fs.Stat(static, "index.html"); err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "Web UI is not built. Run `npm ci && npm run build` in web/ and rebuild the server.",
				http.StatusServiceUnavailable)
		})
	}
	return http.FileServerFS(static)
}

func (s *server) getModel(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"name": s.gen.ModelName()})
}

func (s *server) listSessions(w http.ResponseWriter, r *http.Request) {
	summaries, err := s.repo.List(r.Context())
	if err != nil {
		writeRepositoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, summaries)
}

func (s *server) createSession(w http.ResponseWriter, r *http.Request) {
	created := session.New(time.Now())
	if err := s.repo.Create(r.Context(), created); err != nil {
		writeRepositoryError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *server) getSession(w http.ResponseWriter, r *http.Request) {
	found, err := s.repo.Get(r.Context(), r.PathValue("id"))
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
	updated, err := s.repo.Update(r.Context(), r.PathValue("id"), func(s *session.Session) {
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
