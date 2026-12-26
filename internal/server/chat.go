package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

// chatRequest はVercel AI SDKの既定のリクエスト形式。
// 履歴の正本はサーバー側にあるため、messagesは末尾のユーザー発言だけを使う。
type chatRequest struct {
	ID       string `json:"id"`
	Messages []struct {
		Role  session.Role `json:"role"`
		Parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
			// 以下は type が file のときだけ入る。URLはアップロード済みの添付を指す。
			MediaType string `json:"mediaType"`
			Filename  string `json:"filename"`
			URL       string `json:"url"`
		} `json:"parts"`
	} `json:"messages"`
}

// prompt は末尾のユーザー発言の本文と添付を取り出す。どちらもなければfalseを返す。
func (r chatRequest) prompt() (string, []session.Attachment, bool) {
	if len(r.Messages) == 0 {
		return "", nil, false
	}
	last := r.Messages[len(r.Messages)-1]
	var text strings.Builder
	var attachments []session.Attachment
	for _, part := range last.Parts {
		switch part.Type {
		case "text":
			text.WriteString(part.Text)
		case "file":
			// 別の会話や外部のURLはIDの形にならず、存在しない添付として扱われる。
			id := strings.TrimPrefix(part.URL, attachmentsPath(r.ID))
			attachments = append(attachments, session.NewAttachment(id, part.Filename, part.MediaType))
		}
	}
	hasContent := strings.TrimSpace(text.String()) != "" || len(attachments) > 0
	return text.String(), attachments, last.Role == session.RoleUser && hasContent
}

// chat はユーザー発言を保存し、応答をAI SDKのUI Message Stream形式で逐次返す。
func (s *server) chat(w http.ResponseWriter, r *http.Request) {
	var req chatRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	prompt, attachments, ok := req.prompt()
	if !ok {
		writeError(w, http.StatusBadRequest, "the last message must be a non-empty user message")
		return
	}
	if err := s.checkAttachments(r.Context(), req.ID, attachments); err != nil {
		writeAttachmentError(w, http.StatusBadRequest, err)
		return
	}
	conversation, err := s.Sessions.Update(r.Context(), req.ID, func(s *session.Session) {
		s.Append(session.RoleUser, prompt, time.Now(), attachments...)
	})
	if err != nil {
		writeRepositoryError(w, err)
		return
	}

	stream := newUIMessageStream(w)
	stream.start()
	reply, genErr := s.generate(r.Context(), conversation.Messages, stream)
	if genErr != nil && r.Context().Err() == nil {
		slog.Error("generate reply", "session", req.ID, "error", genErr)
	}

	// 停止操作で接続が切れても、そこまでの応答は履歴に残す。
	saveErr := s.saveReply(context.WithoutCancel(r.Context()), req.ID, reply)
	if saveErr != nil {
		slog.Error("save reply", "session", req.ID, "error", saveErr)
	}

	switch {
	case genErr != nil:
		stream.fail("応答の生成に失敗しました")
	case saveErr != nil:
		stream.fail("応答の保存に失敗しました")
	default:
		stream.finish()
	}
}

func (s *server) generate(ctx context.Context, messages []session.Message, stream *uiMessageStream) (string, error) {
	var reply strings.Builder
	for token, err := range s.Generator.Generate(ctx, messages) {
		if err != nil {
			return reply.String(), err
		}
		reply.WriteString(token)
		stream.delta(token)
	}
	return reply.String(), nil
}

func (s *server) saveReply(ctx context.Context, id, reply string) error {
	if reply == "" {
		return nil
	}
	_, err := s.Sessions.Update(ctx, id, func(s *session.Session) {
		s.Append(session.RoleAssistant, reply, time.Now())
	})
	return err
}

// uiMessageStream はAI SDKのUI Message Stream Protocol（SSE）を書き出す。
// https://ai-sdk.dev/docs/ai-sdk-ui/stream-protocol#ui-message-stream-protocol
//
// 書き込みエラーは接続断を意味し、その場合はリクエストのctxがキャンセルされるため、ここでは扱わない。
type uiMessageStream struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

// 応答は常にテキスト1パートなので、パートIDは固定でよい。
const textPartID = "text"

type streamPart struct {
	Type      string `json:"type"`
	ID        string `json:"id,omitempty"`
	Delta     string `json:"delta,omitempty"`
	ErrorText string `json:"errorText,omitempty"`
}

func newUIMessageStream(w http.ResponseWriter) *uiMessageStream {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Vercel-Ai-Ui-Message-Stream", "v1")
	return &uiMessageStream{w: w, rc: http.NewResponseController(w)}
}

func (s *uiMessageStream) start() {
	s.part(streamPart{Type: "start"})
	s.part(streamPart{Type: "text-start", ID: textPartID})
}

func (s *uiMessageStream) delta(text string) {
	s.part(streamPart{Type: "text-delta", ID: textPartID, Delta: text})
}

func (s *uiMessageStream) finish() {
	s.part(streamPart{Type: "text-end", ID: textPartID})
	s.part(streamPart{Type: "finish"})
	s.data("[DONE]")
}

func (s *uiMessageStream) fail(message string) {
	s.part(streamPart{Type: "error", ErrorText: message})
	s.data("[DONE]")
}

func (s *uiMessageStream) part(p streamPart) {
	b, _ := json.Marshal(p) // 文字列だけの構造体なので失敗しない
	s.data(string(b))
}

func (s *uiMessageStream) data(payload string) {
	_, _ = fmt.Fprintf(s.w, "data: %s\n\n", payload)
	_ = s.rc.Flush()
}
