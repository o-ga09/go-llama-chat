package server

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/o-ga09/go-llama-chat/internal/claude"
)

// maxExtensionRequest は、登録するものの大きさの上限。ファイルはBase64で送るため、中身の上限より大きくする。
const maxExtensionRequest = 8 << 20

func (s *server) listExtensions(w http.ResponseWriter, r *http.Request) {
	s.writeExtensions(w, r, http.StatusOK)
}

func (s *server) writeExtensions(w http.ResponseWriter, r *http.Request, code int) {
	list, err := s.Delegate.Extensions(r.Context())
	if err != nil {
		writeExtensionError(w, err)
		return
	}
	writeJSON(w, code, list)
}

func (s *server) createExtension(w http.ResponseWriter, r *http.Request) {
	e, ok := decodeExtension(w, r)
	if !ok {
		return
	}
	if err := s.Delegate.CreateExtension(r.Context(), e); err != nil {
		writeExtensionError(w, err)
		return
	}
	s.writeExtensions(w, r, http.StatusCreated)
}

func (s *server) updateExtension(w http.ResponseWriter, r *http.Request) {
	e, ok := decodeExtension(w, r)
	if !ok {
		return
	}
	e.Kind = claude.ExtensionKind(r.PathValue("kind")) // 種類は変えられない
	if err := s.Delegate.UpdateExtension(r.Context(), r.PathValue("name"), e); err != nil {
		writeExtensionError(w, err)
		return
	}
	s.writeExtensions(w, r, http.StatusOK)
}

func (s *server) deleteExtension(w http.ResponseWriter, r *http.Request) {
	err := s.Delegate.DeleteExtension(r.Context(), claude.ExtensionKind(r.PathValue("kind")), r.PathValue("name"))
	if err != nil {
		writeExtensionError(w, err)
		return
	}
	s.writeExtensions(w, r, http.StatusOK)
}

// readExtension は、選んだファイルを読み、登録する前に確かめられる形で返す。保存はしない。
func (s *server) readExtension(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxExtensionRequest))
	if err != nil {
		writeExtensionBodyError(w, err)
		return
	}
	query := r.URL.Query()
	draft, err := claude.ReadExtension(claude.ExtensionKind(query.Get("kind")), query.Get("name"), data)
	if err != nil {
		writeExtensionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, draft)
}

func decodeExtension(w http.ResponseWriter, r *http.Request) (claude.Extension, bool) {
	var e claude.Extension
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxExtensionRequest)).Decode(&e); err != nil {
		writeExtensionBodyError(w, err)
		return e, false
	}
	return e, true
}

func writeExtensionBodyError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "ファイルが大きすぎます。合計5MBまでにしてください。")
		return
	}
	writeError(w, http.StatusBadRequest, "invalid request body")
}

func writeExtensionError(w http.ResponseWriter, err error) {
	var invalid *claude.InputError
	switch {
	case errors.As(err, &invalid):
		writeError(w, http.StatusBadRequest, invalid.Message)
	case errors.Is(err, claude.ErrExtensionExists):
		writeError(w, http.StatusConflict, "同じ名前のものを登録しています。別の名前にするか、一覧から変更してください。")
	case errors.Is(err, claude.ErrExtensionNotFound):
		writeError(w, http.StatusNotFound, "見つかりませんでした。すでに削除したか、名前を変えたかもしれません。")
	default:
		slog.Error("claude extensions", "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error")
	}
}
