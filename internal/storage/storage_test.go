package storage_test

import (
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/storage"
	"github.com/o-ga09/go-llama-chat/internal/storage/storagetest"
)

// どちらの保存先でも、同じように使えること。
func TestStore(t *testing.T) {
	stores := map[string]func(t *testing.T) storage.Store{
		"Vault":         func(t *testing.T) storage.Store { return storage.NewDir(t.TempDir()) },
		"Cloud Storage": func(t *testing.T) storage.Store { return storagetest.NewBucket(t) },
	}
	for name, open := range stores {
		t.Run(name, func(t *testing.T) {
			t.Run("正常系: まだなければ、nilから更新を始める", func(t *testing.T) {
				s := open(t)
				_, err := s.Read(t.Context(), "a/b.json")
				require.ErrorIs(t, err, fs.ErrNotExist)

				require.NoError(t, s.Update(t.Context(), "a/b.json", func(old []byte) ([]byte, error) {
					assert.Nil(t, old)
					return []byte("1"), nil
				}))
				require.NoError(t, s.Update(t.Context(), "a/b.json", func(old []byte) ([]byte, error) {
					return append(old, '2'), nil
				}))

				got, err := s.Read(t.Context(), "a/b.json")
				require.NoError(t, err)
				assert.Equal(t, "12", string(got))
			})

			t.Run("異常系: 更新の途中で失敗したら、何も変えない", func(t *testing.T) {
				s, cause := open(t), errors.New("invalid")
				require.NoError(t, s.Append(t.Context(), "a", []byte("1")))
				err := s.Update(t.Context(), "a", func([]byte) ([]byte, error) { return []byte("2"), cause })
				require.ErrorIs(t, err, cause)
				got, err := s.Read(t.Context(), "a")
				require.NoError(t, err)
				assert.Equal(t, "1", string(got))
			})

			t.Run("正常系: 同時に更新や追記をしても、どれも失われない", func(t *testing.T) {
				s := open(t)
				var wg sync.WaitGroup
				for range 8 {
					wg.Go(func() { assert.NoError(t, s.Append(t.Context(), "log/a", []byte("x"))) })
					wg.Go(func() {
						assert.NoError(t, s.Update(t.Context(), "doc/a", func(old []byte) ([]byte, error) { return append(old, 'x'), nil }))
					})
				}
				wg.Wait()
				for _, name := range []string{"log/a", "doc/a"} {
					got, err := s.Read(t.Context(), name)
					require.NoError(t, err)
					assert.Len(t, got, 8, name)
				}
			})

			t.Run("異常系: 新しく作るときは、あるものを上書きしない", func(t *testing.T) {
				s := open(t)
				require.NoError(t, s.Create(t.Context(), "Claude/題名/a.txt", strings.NewReader("1")))
				err := s.Create(t.Context(), "Claude/題名/a.txt", strings.NewReader("2"))
				require.ErrorIs(t, err, fs.ErrExist)
				got, err := s.Read(t.Context(), "Claude/題名/a.txt")
				require.NoError(t, err)
				assert.Equal(t, "1", string(got))
			})

			t.Run("正常系: 置き換えと削除ができる", func(t *testing.T) {
				s, cause := open(t), errors.New("connection lost")
				require.NoError(t, s.Replace(t.Context(), "a/b", strings.NewReader("1")))
				require.NoError(t, s.Replace(t.Context(), "a/b", strings.NewReader("2")))
				err := s.Replace(t.Context(), "a/b", io.MultiReader(strings.NewReader("途中"), iotest.ErrReader(cause)))
				require.ErrorIs(t, err, cause)
				got, err := s.Read(t.Context(), "a/b")
				require.NoError(t, err)
				assert.Equal(t, "2", string(got), "失敗したら、前のものを残すこと")
				require.NoError(t, s.Remove(t.Context(), "a/b"))
				require.NoError(t, s.Remove(t.Context(), "a/b"), "なければ何もしないこと")
				_, err = s.Read(t.Context(), "a/b")
				assert.ErrorIs(t, err, fs.ErrNotExist)
			})

			t.Run("正常系: 下の階層も含めて一覧にする", func(t *testing.T) {
				s := open(t)
				for _, name := range []string{"a/c/2", "a/1", "ab/3"} {
					require.NoError(t, s.Create(t.Context(), name, strings.NewReader("x")))
				}
				entries, err := s.Walk(t.Context(), "a")
				require.NoError(t, err)
				require.Len(t, entries, 2)
				assert.Equal(t, "a/1", entries[0].Name)
				assert.Equal(t, "a/c/2", entries[1].Name)
				assert.WithinDuration(t, time.Now(), entries[0].UpdatedAt, time.Minute)
				entries, err = s.Walk(t.Context(), "missing")
				require.NoError(t, err)
				assert.Empty(t, entries)
			})

			t.Run("異常系: 途中で読み込みに失敗したら、何も残さない", func(t *testing.T) {
				s, cause := open(t), errors.New("connection lost")
				err := s.Create(t.Context(), "a", io.MultiReader(strings.NewReader("途中"), iotest.ErrReader(cause)))
				require.ErrorIs(t, err, cause)
				_, err = s.Read(t.Context(), "a")
				assert.ErrorIs(t, err, fs.ErrNotExist)
			})
		})
	}
}

func TestDir_DoesNotFollowLinksOutside(t *testing.T) {
	vault, outside := t.TempDir(), t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(vault, "Claude")))
	err := storage.NewDir(vault).Create(t.Context(), "Claude/a.txt", strings.NewReader("x"))
	require.Error(t, err)
	require.NotErrorIs(t, err, fs.ErrExist, "名前の重複と区別できること")
	entries, err := os.ReadDir(outside)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestBucket_Open(t *testing.T) {
	b := storagetest.NewBucket(t)
	require.NoError(t, b.Create(t.Context(), "a", strings.NewReader("0123456789")))
	_, err := b.Open(t.Context(), "missing")
	require.ErrorIs(t, err, fs.ErrNotExist)

	r, err := b.Open(t.Context(), "a")
	require.NoError(t, err)
	defer func() { assert.NoError(t, r.Close()) }()
	require.NoError(t, iotest.TestReader(r, []byte("0123456789")), "どこからでも読めること")
	_, err = r.Seek(-1, io.SeekStart)
	require.Error(t, err)
}

func TestBucket_List(t *testing.T) {
	b := storagetest.NewBucket(t)
	require.NoError(t, b.UpdateWithMetadata(t.Context(), "chats/a.json", func([]byte) ([]byte, map[string]string, error) {
		return []byte("{}"), map[string]string{"summary": "題名"}, nil
	}))
	require.NoError(t, b.Create(t.Context(), "chats/attachments/a/1", strings.NewReader("x")))
	require.NoError(t, b.Create(t.Context(), "other", strings.NewReader("x")))

	got, err := b.List(t.Context(), "chats")

	require.NoError(t, err)
	assert.Equal(t, []storage.Object{{Name: "a.json", Metadata: map[string]string{"summary": "題名"}}}, got, "中のフォルダーは含めないこと")
}

func TestOpenBucket_Errors(t *testing.T) {
	storagetest.NewBucket(t) // 偽のCloud Storageにつなぐ
	for _, location := range []string{"", "bucket", "s3://bucket", "gs://", "gs:///data", "gs://bucket?x=1", "gs://no-such-bucket/data"} {
		t.Run(location, func(t *testing.T) {
			_, err := storage.OpenBucket(t.Context(), location)
			assert.Error(t, err)
		})
	}
}

func TestBucket_Update_ResponseLost(t *testing.T) {
	storagetest.NewBucket(t)
	upstream, err := url.Parse(os.Getenv("STORAGE_EMULATOR_HOST"))
	require.NoError(t, err)
	proxy, lost := httputil.NewSingleHostReverseProxy(upstream), false
	proxy.ModifyResponse = func(res *http.Response) error {
		if !lost && strings.HasPrefix(res.Request.URL.Path, "/upload/") {
			lost = true
			res.StatusCode = http.StatusServiceUnavailable
		}
		return nil
	}
	unstable := httptest.NewServer(proxy)
	t.Cleanup(unstable.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", unstable.URL)
	b, err := storage.OpenBucket(t.Context(), "gs://test/data")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, b.Close()) })

	require.NoError(t, b.Append(t.Context(), "a", []byte("x")))

	assert.True(t, lost)
	got, err := b.Read(t.Context(), "a")
	require.NoError(t, err)
	assert.Equal(t, "x", string(got), "書き込めていた更新を、二重に反映しないこと")
}
