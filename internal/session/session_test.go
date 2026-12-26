package session_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

var baseTime = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

func TestNew(t *testing.T) {
	s := session.New(baseTime)

	assert.Regexp(t, `^20261226-120000-[0-9a-f]{8}$`, s.ID)
	assert.Equal(t, "新しい会話", s.Title)
	assert.False(t, s.Pinned)
	assert.Equal(t, baseTime, s.CreatedAt)
	assert.Equal(t, baseTime, s.UpdatedAt)
	assert.NotNil(t, s.Messages, "JSONでnullではなく空配列になること")
	assert.NotEqual(t, s.ID, session.New(baseTime).ID, "同時刻でもIDは衝突しないこと")
}

func TestSession_Append(t *testing.T) {
	tests := []struct {
		name      string
		content   string
		wantTitle string
	}{
		{name: "正常系: 最初のユーザー発言がタイトルになる", content: "egress proxyの調査", wantTitle: "egress proxyの調査"},
		{name: "正常系: 複数行なら最初の空でない行を使う", content: "\n\n  一行目  \n二行目", wantTitle: "一行目"},
		{name: "正常系: 長い発言は40文字で省略する", content: strings.Repeat("あ", 41), wantTitle: strings.Repeat("あ", 40) + "…"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := session.New(baseTime)
			later := baseTime.Add(time.Minute)

			m := s.Append(session.RoleUser, tt.content, later)

			assert.Equal(t, tt.wantTitle, s.Title)
			assert.Equal(t, later, s.UpdatedAt)
			assert.Equal(t, tt.content, m.Content)
			assert.NotEmpty(t, m.ID)
			require.Len(t, s.Messages, 1)
			assert.Equal(t, m, s.Messages[0])
		})
	}

	t.Run("正常系: 2回目以降の発言ではタイトルを変えない", func(t *testing.T) {
		s := session.New(baseTime)
		s.Append(session.RoleUser, "最初", baseTime)
		s.Append(session.RoleAssistant, "応答", baseTime)
		s.Append(session.RoleUser, "次", baseTime)
		assert.Equal(t, "最初", s.Title)
	})

	t.Run("正常系: 添付だけの発言では、最初のファイル名がタイトルになる", func(t *testing.T) {
		s := session.New(baseTime)
		attachments := []session.Attachment{{ID: "1", Name: "猫.png", MediaType: "image/png"}, {ID: "2", Name: "b.pdf"}}

		m := s.Append(session.RoleUser, "", baseTime, attachments...)

		assert.Equal(t, "猫.png", s.Title)
		assert.Equal(t, attachments, m.Attachments)
	})

	t.Run("正常系: 本文があれば、添付より本文をタイトルに優先する", func(t *testing.T) {
		s := session.New(baseTime)
		s.Append(session.RoleUser, "この写真は？", baseTime, session.Attachment{ID: "1", Name: "猫.png"})
		assert.Equal(t, "この写真は？", s.Title)
	})
}
