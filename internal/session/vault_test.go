package session_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

func newRepo(t *testing.T) (*session.VaultRepository, string) {
	t.Helper()
	vault := t.TempDir()
	repo, err := session.NewVaultRepository(vault)
	require.NoError(t, err)
	return repo, filepath.Join(vault, "chats")
}

func newConversation() *session.Session {
	s := session.New(baseTime)
	s.Append(session.RoleUser, "こんにちは: \"引用\"", baseTime)
	s.Append(session.RoleAssistant, "# 見出し\n\n本文 <b>", baseTime.Add(time.Second))
	return s
}

func TestVaultRepository_CreateAndGet(t *testing.T) {
	repo, _ := newRepo(t)
	want := newConversation()
	require.NoError(t, repo.Create(t.Context(), want))

	got, err := repo.Get(t.Context(), want.ID)

	require.NoError(t, err)
	assert.Equal(t, want, got)
}

func TestVaultRepository_WritesJSONAndMarkdown(t *testing.T) {
	repo, dir := newRepo(t)
	s := newConversation()
	require.NoError(t, repo.Create(t.Context(), s))

	rawJSON, err := os.ReadFile(filepath.Join(dir, s.ID+".json"))
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(rawJSON, &doc))
	assert.ElementsMatch(t,
		[]string{"id", "title", "pinned", "createdAt", "updatedAt", "messages"},
		keys(doc), "1セッション=1ドキュメントで完結すること")

	rawMD, err := os.ReadFile(filepath.Join(dir, s.ID+".md"))
	require.NoError(t, err)
	assert.Equal(t, `---
id: `+s.ID+`
title: "こんにちは: \"引用\""
created: 2026-12-26T12:00:00Z
updated: 2026-12-26T12:00:01Z
pinned: false
tags:
  - chat
---

# こんにちは: "引用"

## User

こんにちは: "引用"

## Assistant

# 見出し

本文 <b>
`, string(rawMD))

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 2, "一時ファイルが残らないこと")
}

func TestVaultRepository_WritesAttachments(t *testing.T) {
	repo, dir := newRepo(t)
	s := session.New(baseTime)
	s.Append(session.RoleUser, "見て", baseTime,
		session.Attachment{ID: "0123456789abcdef.png", Name: "猫[1].png", MediaType: "image/png"},
		session.Attachment{ID: "0123456789abcde0.mp4", Name: "動画.mp4", MediaType: "video/mp4"},
		session.Attachment{ID: "0123456789abcde1.pdf", Name: "資料.pdf", MediaType: "application/pdf"},
		session.Attachment{ID: "0123456789abcde2.zip", Name: "a.zip", MediaType: "application/zip"},
	)
	s.Append(session.RoleUser, "", baseTime, session.Attachment{ID: "0123456789abcde3.png", Name: "b.png", MediaType: "image/png"})
	require.NoError(t, repo.Create(t.Context(), s))

	got, err := repo.Get(t.Context(), s.ID)
	require.NoError(t, err)
	assert.Equal(t, s, got)

	rawMD, err := os.ReadFile(filepath.Join(dir, s.ID+".md"))
	require.NoError(t, err)
	base := "attachments/" + s.ID + "/"
	assert.Contains(t, string(rawMD), `
## User

![猫\[1\].png](`+base+`0123456789abcdef.png)
![動画.mp4](`+base+`0123456789abcde0.mp4)
![資料.pdf](`+base+`0123456789abcde1.pdf)
[a.zip](`+base+`0123456789abcde2.zip)

見て

## User

![b.png](`+base+`0123456789abcde3.png)
`, "ノートからの相対パスで埋め込み、Obsidianで表示できること")
}

func TestVaultRepository_Get_NotFound(t *testing.T) {
	repo, dir := newRepo(t)
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(dir), "secret.json"), []byte(`{"id":"secret"}`), 0o600))

	for _, id := range []string{"20261226-120000-00000000", "../secret", "", "."} {
		t.Run(id, func(t *testing.T) {
			_, err := repo.Get(t.Context(), id)
			assert.ErrorIs(t, err, session.ErrNotFound)
		})
	}
}

func TestVaultRepository_List(t *testing.T) {
	repo, dir := newRepo(t)
	empty, err := repo.List(t.Context())
	require.NoError(t, err)
	assert.NotNil(t, empty)
	assert.Empty(t, empty)

	older, newer := session.New(baseTime), session.New(baseTime.Add(time.Hour))
	require.NoError(t, repo.Create(t.Context(), older))
	require.NoError(t, repo.Create(t.Context(), newer))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "20261226-120000-deadbeef.json"), []byte("{broken"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "other.json"), []byte("{}"), 0o600))

	got, err := repo.List(t.Context())

	require.NoError(t, err, "壊れたファイルが1つあっても一覧は取得できること")
	require.Len(t, got, 2)
	assert.Equal(t, []string{newer.ID, older.ID}, []string{got[0].ID, got[1].ID}, "更新の新しい順")
}

func TestVaultRepository_Update(t *testing.T) {
	t.Run("正常系: 別プロセス相当のリポジトリからも更新が見える", func(t *testing.T) {
		repo, dir := newRepo(t)
		s := session.New(baseTime)
		require.NoError(t, repo.Create(t.Context(), s))

		updated, err := repo.Update(t.Context(), s.ID, func(s *session.Session) { s.Pinned = true })
		require.NoError(t, err)
		assert.True(t, updated.Pinned)

		other, err := session.NewVaultRepository(filepath.Dir(dir))
		require.NoError(t, err)
		got, err := other.Get(t.Context(), s.ID)
		require.NoError(t, err)
		assert.True(t, got.Pinned)
	})

	t.Run("正常系: 並行更新で発言が失われない", func(t *testing.T) {
		repo, _ := newRepo(t)
		s := session.New(baseTime)
		require.NoError(t, repo.Create(t.Context(), s))

		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				_, err := repo.Update(t.Context(), s.ID, func(s *session.Session) {
					s.Append(session.RoleUser, "x", baseTime)
				})
				assert.NoError(t, err)
			})
		}
		wg.Wait()

		got, err := repo.Get(t.Context(), s.ID)
		require.NoError(t, err)
		assert.Len(t, got.Messages, 20)
	})

	t.Run("異常系: 存在しないセッション", func(t *testing.T) {
		repo, _ := newRepo(t)
		_, err := repo.Update(t.Context(), "20261226-120000-00000000", func(*session.Session) {})
		assert.ErrorIs(t, err, session.ErrNotFound)
	})
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
