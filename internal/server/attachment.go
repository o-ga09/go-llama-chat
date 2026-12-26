package server

import (
	"context"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

// maxAttachmentBytes は1ファイルの上限。画面側の MAX_ATTACHMENT_BYTES と揃える。
const maxAttachmentBytes = 200 << 20

// inlineMediaTypes は、ブラウザで直接開いてよい種類。
// HTMLやSVGを開くと、中のスクリプトがこのアプリのAPIを操作できてしまうため、これ以外は保存させる。
var inlineMediaTypes = []string{
	"image/png", "image/jpeg", "image/gif", "image/webp", "image/avif",
	"video/mp4", "video/webm", "video/quicktime",
	"application/pdf",
}

func attachmentsPath(sessionID string) string {
	return "/api/sessions/" + sessionID + "/attachments/"
}

// uploadAttachment は本文をそのままファイルとして保存する。
// 名前と種類は、発言と一緒に送られたときに会話へ記録する。
func (s *server) uploadAttachment(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if _, err := s.Sessions.Get(r.Context(), sessionID); err != nil {
		writeRepositoryError(w, err)
		return
	}
	body := http.MaxBytesReader(w, r.Body, maxAttachmentBytes)
	id, err := s.Attachments.Save(r.Context(), sessionID, r.URL.Query().Get("name"), body)
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		writeError(w, http.StatusRequestEntityTooLarge, "attachment is too large")
		return
	}
	if err != nil {
		writeAttachmentError(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"id": id})
}

func (s *server) getAttachment(w http.ResponseWriter, r *http.Request) {
	found, err := s.Sessions.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeRepositoryError(w, err)
		return
	}
	attachment, ok := found.Attachment(r.PathValue("attachmentID"))
	if !ok {
		writeAttachmentError(w, http.StatusNotFound, session.ErrAttachmentNotFound)
		return
	}
	content, err := s.Attachments.Open(r.Context(), found.ID, attachment.ID)
	if err != nil {
		writeAttachmentError(w, http.StatusNotFound, err)
		return
	}
	defer func() { _ = content.Close() }()

	disposition := "attachment"
	if slices.Contains(inlineMediaTypes, attachment.MediaType) {
		disposition = "inline"
	}
	h := w.Header()
	h.Set("Content-Type", attachment.MediaType)
	h.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": attachment.Name}))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, max-age=31536000, immutable") // 同じIDの中身は変わらない
	http.ServeContent(w, r, "", time.Time{}, content)
}

// checkAttachments は、発言に含める添付がすべて保存済みであることを確かめる。
func (s *server) checkAttachments(ctx context.Context, sessionID string, attachments []session.Attachment) error {
	for _, a := range attachments {
		content, err := s.Attachments.Open(ctx, sessionID, a.ID)
		if err != nil {
			return err
		}
		_ = content.Close()
	}
	return nil
}

func writeAttachmentError(w http.ResponseWriter, notFoundStatus int, err error) {
	if errors.Is(err, session.ErrAttachmentNotFound) {
		writeError(w, notFoundStatus, "attachment not found")
		return
	}
	slog.Error("attachment store", "error", err)
	writeError(w, http.StatusInternalServerError, "internal server error")
}
