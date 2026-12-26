package session_test

import (
	"errors"
	"io"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/session"
	"github.com/o-ga09/go-llama-chat/internal/storage/storagetest"
)

func TestBucketRepository(t *testing.T) {
	t.Run("正常系: 作った会話を読め、求められるまでノートは作らない", func(t *testing.T) {
		b := storagetest.NewBucket(t)
		repo := session.NewBucketRepository(b)
		want := newConversation()
		require.NoError(t, repo.Create(t.Context(), want))

		got, err := repo.Get(t.Context(), want.ID)
		require.NoError(t, err)
		assert.Equal(t, want, got)
		_, err = b.Read(t.Context(), "chats/"+want.ID+".md")
		require.ErrorIs(t, err, fs.ErrNotExist)

		location, err := repo.ExportNote(t.Context(), want.ID)
		require.NoError(t, err)
		assert.Equal(t, "gs://test/data/chats/"+want.ID+".md", location)
		note, err := b.Read(t.Context(), "chats/"+want.ID+".md")
		require.NoError(t, err)
		assert.Contains(t, string(note), "# 見出し\n\n本文 <b>\n")
	})

	t.Run("異常系: 同じIDの会話を上書きしない", func(t *testing.T) {
		repo := session.NewBucketRepository(storagetest.NewBucket(t))
		s := newConversation()
		require.NoError(t, repo.Create(t.Context(), s))
		require.ErrorIs(t, repo.Create(t.Context(), s), fs.ErrExist)
	})

	t.Run("異常系: 存在しない会話", func(t *testing.T) {
		b := storagetest.NewBucket(t)
		repo := session.NewBucketRepository(b)
		require.NoError(t, b.Create(t.Context(), "secret.json", strings.NewReader("{}")))
		for _, id := range []string{"20261226-120000-00000000", "../secret", "", "."} {
			_, err := repo.Get(t.Context(), id)
			require.ErrorIs(t, err, session.ErrNotFound, id)
			_, err = repo.Update(t.Context(), id, func(*session.Session) { t.Error("呼ばれないこと") })
			require.ErrorIs(t, err, session.ErrNotFound, id)
			_, err = repo.ExportNote(t.Context(), id)
			require.ErrorIs(t, err, session.ErrNotFound, id)
		}
	})

	t.Run("正常系: 一覧は、会話の中身を読まずに更新の新しい順に返す", func(t *testing.T) {
		b := storagetest.NewBucket(t)
		repo := session.NewBucketRepository(b)
		empty, err := repo.List(t.Context())
		require.NoError(t, err)
		assert.NotNil(t, empty)
		assert.Empty(t, empty)

		older, newer := newConversation(), session.New(baseTime.Add(time.Hour))
		require.NoError(t, repo.Create(t.Context(), older))
		require.NoError(t, repo.Create(t.Context(), newer))
		_, err = repo.ExportNote(t.Context(), older.ID)
		require.NoError(t, err)
		pinned, err := repo.Update(t.Context(), older.ID, func(s *session.Session) { s.Pinned = true })
		require.NoError(t, err)

		got, err := repo.List(t.Context())
		require.NoError(t, err)
		assert.Equal(t, []session.Summary{newer.Summary, pinned.Summary}, got)
	})

	t.Run("正常系: 要約のない会話は、中身を読んで一覧に含める", func(t *testing.T) {
		b := storagetest.NewBucket(t)
		require.NoError(t, b.Create(t.Context(), "chats/20261226-120000-deadbeef.json",
			strings.NewReader(`{"id":"20261226-120000-deadbeef","title":"手で写した会話"}`)))
		require.NoError(t, b.Create(t.Context(), "chats/20261226-120000-deadbee0.json", strings.NewReader("{broken")))
		require.NoError(t, b.Create(t.Context(), "chats/other.json", strings.NewReader("{}")))
		got, err := session.NewBucketRepository(b).List(t.Context())
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "手で写した会話", got[0].Title)
	})

	t.Run("正常系: 別々のプロセスから同時に更新しても、発言が失われない", func(t *testing.T) {
		b := storagetest.NewBucket(t)
		service, job := session.NewBucketRepository(b), session.NewBucketRepository(b)
		s := session.New(baseTime)
		require.NoError(t, service.Create(t.Context(), s))
		var wg sync.WaitGroup
		for range 5 {
			for _, repo := range []*session.BucketRepository{service, job} {
				wg.Go(func() {
					_, err := repo.Update(t.Context(), s.ID, func(s *session.Session) { s.Append(session.RoleUser, "x", baseTime) })
					assert.NoError(t, err)
				})
			}
		}
		wg.Wait()
		got, err := service.Get(t.Context(), s.ID)
		require.NoError(t, err)
		assert.Len(t, got.Messages, 10)
	})
}

func TestBucketAttachmentStore(t *testing.T) {
	const sessionID = "20261226-120000-0123abcd"
	b := storagetest.NewBucket(t)
	store := session.NewBucketAttachmentStore(b)

	id, err := store.Save(t.Context(), sessionID, "動画.MP4", strings.NewReader("0123456789"))
	require.NoError(t, err)
	assert.Regexp(t, `^[0-9a-f]{16}\.mp4$`, id)
	f, err := store.Open(t.Context(), sessionID, id)
	require.NoError(t, err)
	defer func() { assert.NoError(t, f.Close()) }()
	_, err = f.Seek(7, io.SeekStart)
	require.NoError(t, err)
	content, err := io.ReadAll(f)
	require.NoError(t, err)
	assert.Equal(t, "789", string(content))

	for _, tt := range [][2]string{{sessionID, "0123456789abcdef.png"}, {"20261226-120000-ffffffff", id}, {sessionID, "../../x.json"}, {"..", id}} {
		_, err := store.Open(t.Context(), tt[0], tt[1])
		require.ErrorIs(t, err, session.ErrAttachmentNotFound, tt)
	}

	_, err = store.Save(t.Context(), "../x", "a.png", strings.NewReader("x"))
	require.ErrorIs(t, err, session.ErrNotFound)
	cause := errors.New("connection lost")
	_, err = store.Save(t.Context(), sessionID, "a.png", io.MultiReader(strings.NewReader("途中"), iotest.ErrReader(cause)))
	require.ErrorIs(t, err, cause)
	objects, err := b.List(t.Context(), "chats/attachments/"+sessionID)
	require.NoError(t, err)
	assert.Len(t, objects, 1, "書きかけのものを残さないこと")
}
