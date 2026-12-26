package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/o-ga09/go-llama-chat/internal/chat"
	"github.com/o-ga09/go-llama-chat/internal/claude"
	"github.com/o-ga09/go-llama-chat/internal/session"
)

// chatRequest はVercel AI SDKの既定のリクエスト形式。
// 履歴の正本はサーバー側にあるため、messagesは末尾のユーザー発言だけを使う。
type chatRequest struct {
	ID string `json:"id"`
	// Target は応答する相手。auto なら、手元のモデルに任せられるかをサーバーが判断する。
	Target string `json:"target"`
	// Repository は、Claudeに扱わせるリポジトリ。会話で最初に指定したものだけを使う。
	Repository *session.CodeRepository `json:"repository"`
	Messages   []struct {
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

// sendMessage はユーザー発言を保存し、応答をAI SDKのUI Message Stream形式で逐次返す。
func (s *server) sendMessage(w http.ResponseWriter, r *http.Request) {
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
	reply, err := s.Chat.Send(r.Context(), chat.Request{
		SessionID: req.ID, Target: req.Target, Repository: req.Repository, Text: prompt, Attachments: attachments,
	})
	switch {
	case errors.Is(err, claude.ErrRepository):
		writeError(w, http.StatusBadRequest, "repository is not available")
	case err != nil:
		writeRepositoryError(w, err)
	default:
		streamReply(w, r, reply)
	}
}

// streamReply は、応答の経過を最後まで流す。
func streamReply(w http.ResponseWriter, r *http.Request, reply chat.Reply) {
	stream := newUIMessageStream(w)
	stream.start()
	err := reply(r.Context(), stream)
	switch {
	case err == nil:
		stream.finish()
	case errors.Is(err, chat.ErrGenerate), errors.Is(err, chat.ErrSave):
		stream.fail(err.Error())
	default:
		if r.Context().Err() == nil {
			slog.Error("stream reply", "error", err)
		}
		stream.fail("経過を取得できませんでした")
	}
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
	Data      any    `json:"data,omitempty"`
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

func (s *uiMessageStream) Delta(text string) {
	s.part(streamPart{Type: "text-delta", ID: textPartID, Delta: text})
}

// Message は発言全体の最新の状態を送る。画面は、それまでに受け取った内容と置き換える。
func (s *uiMessageStream) Message(m session.Message) {
	s.part(streamPart{Type: "data-message", Data: m})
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
	b, _ := json.Marshal(p) // 文字列と発言だけなので失敗しない
	s.data(string(b))
}

func (s *uiMessageStream) data(payload string) {
	_, _ = fmt.Fprintf(s.w, "data: %s\n\n", payload)
	_ = s.rc.Flush()
}
