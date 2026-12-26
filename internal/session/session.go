// Package session は会話履歴のドメインモデルと永続化を提供する。
//
// Web UIとCLIは同じ Repository を参照することで、どちらの入口からも同一のセッション一覧を扱う。
package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"
)

// ErrNotFound は指定したセッションが存在しないことを表す。
var ErrNotFound = errors.New("session not found")

const (
	defaultTitle  = "新しい会話"
	maxTitleRunes = 40
)

// Role は発言者の種別。
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Message は会話内の1発言。
type Message struct {
	ID        string    `json:"id"`
	Role      Role      `json:"role"`
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"createdAt"`
	// Attachments があれば、Contentは空のことがある。
	Attachments []Attachment `json:"attachments,omitempty"`
	// Delegation は、この応答をClaudeに任せたときと、任せるか尋ねているときに入る。
	Delegation *Delegation `json:"delegation,omitempty"`
}

// Summary は一覧表示に使う、発言本文を除いたセッション情報。
type Summary struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Pinned    bool      `json:"pinned"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// Session は1つの会話。1セッションが1ドキュメントで完結する構造にしてあり、
// ドキュメント指向のNoSQLへそのまま保存できる。
type Session struct {
	Summary
	// Repository は、Claudeが扱うリポジトリ。最初に任せたときに決まり、以後は変わらない。
	Repository *CodeRepository `json:"repository,omitempty"`
	Messages   []Message       `json:"messages"`
}

// Repository は会話履歴の保存先を抽象化する。
type Repository interface {
	Create(ctx context.Context, s *Session) error
	// Get は存在しないIDに対して ErrNotFound を返す。
	Get(ctx context.Context, id string) (*Session, error)
	// List は更新の新しい順に返す。
	List(ctx context.Context) ([]Summary, error)
	// Update は読み込み・fnの適用・保存を不可分に行い、更新後のセッションを返す。
	// ほかの更新と重なると、読み直した会話でfnを呼び直すことがある。
	// 存在しないIDに対しては ErrNotFound を返す。
	Update(ctx context.Context, id string, fn func(*Session)) (*Session, error)
}

// New は空のセッションを作る。IDは作成時刻順に並び、ファイル名にも使える。
func New(now time.Time) *Session {
	return &Session{
		Summary: Summary{
			ID:        now.UTC().Format("20060102-150405") + "-" + randomHex(4),
			Title:     defaultTitle,
			CreatedAt: now,
			UpdatedAt: now,
		},
		Messages: []Message{},
	}
}

// Append は発言を末尾に追加する。最初のユーザー発言はタイトルにもなる。
func (s *Session) Append(role Role, content string, now time.Time, attachments ...Attachment) Message {
	if len(s.Messages) == 0 && role == RoleUser {
		titleSource := content
		if strings.TrimSpace(content) == "" && len(attachments) > 0 {
			titleSource = attachments[0].Name
		}
		s.Title = titleFrom(titleSource)
	}
	m := NewMessage(role, content, now, attachments...)
	s.Put(m, now)
	return m
}

// NewMessage はIDを発行して発言を作る。
func NewMessage(role Role, content string, now time.Time, attachments ...Attachment) Message {
	return Message{ID: "msg-" + randomHex(8), Role: role, Content: content, CreatedAt: now, Attachments: attachments}
}

// Put は発言を末尾に加える。同じIDの発言があれば、その場所で置き換える。
// 中身のない応答は残さない。
func (s *Session) Put(m Message, now time.Time) {
	i := slices.IndexFunc(s.Messages, func(existing Message) bool { return existing.ID == m.ID })
	empty := m.Role == RoleAssistant && m.Content == "" && m.Delegation == nil
	switch {
	case i < 0 && empty:
		return
	case i < 0:
		s.Messages = append(s.Messages, m)
	case empty:
		s.Messages = slices.Delete(s.Messages, i, i+1)
	default:
		s.Messages[i] = m
	}
	s.UpdatedAt = now
}

// Attachment は、いずれかの発言に含まれる添付を探す。
func (s *Session) Attachment(id string) (Attachment, bool) {
	for _, m := range s.Messages {
		for _, a := range m.Attachments {
			if a.ID == id {
				return a, true
			}
		}
	}
	return Attachment{}, false
}

func titleFrom(content string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(content), "\n")
	runes := []rune(strings.TrimSpace(line))
	if len(runes) == 0 {
		return defaultTitle
	}
	if len(runes) > maxTitleRunes {
		return string(runes[:maxTitleRunes]) + "…"
	}
	return string(runes)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand.Read はエラーを返さない
	return hex.EncodeToString(b)
}
