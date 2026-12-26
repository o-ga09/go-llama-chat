package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/chat"
	"github.com/o-ga09/go-llama-chat/internal/profile"
	"github.com/o-ga09/go-llama-chat/internal/server"
	"github.com/o-ga09/go-llama-chat/internal/session"
	"github.com/o-ga09/go-llama-chat/internal/storage"
	"github.com/o-ga09/go-llama-chat/internal/storage/storagetest"
)

// fakeGenerator は渡されたトークンを順に返し、受け取った会話を記録する。
type fakeGenerator struct {
	tokens   []string
	err      error
	block    bool // tokensを返した後、キャンセルされるまで待つ
	yes      bool // AskYesNoの答え
	received []session.Message
}

func (g *fakeGenerator) AskYesNo(context.Context, string) (bool, error) { return g.yes, nil }

func (g *fakeGenerator) ModelName() string { return "fake-model" }

func (g *fakeGenerator) Generate(ctx context.Context, messages []session.Message) iter.Seq2[string, error] {
	g.received = messages
	return func(yield func(string, error) bool) {
		for _, token := range g.tokens {
			if !yield(token, nil) {
				return
			}
		}
		if g.block {
			<-ctx.Done()
			yield("", ctx.Err())
			return
		}
		if g.err != nil {
			yield("", g.err)
		}
	}
}

type fixture struct {
	repo     session.Repository
	gen      *fakeGenerator
	delegate *fakeDelegate
	vault    string
	url      string
}

// newFixture はサーバーを起動する。genがnilなら、手元のモデルがない。
func newFixture(t *testing.T, gen *fakeGenerator) fixture {
	t.Helper()
	var generator chat.Generator
	if gen != nil {
		generator = gen
	}
	vault := t.TempDir()
	repo, err := session.NewVaultRepository(vault)
	require.NoError(t, err)
	static := fstest.MapFS{"index.html": {Data: []byte("<html>app</html>")}}
	delegate := newFakeDelegate(t, vault)
	attachments := session.NewVaultAttachmentStore(vault)
	srv := httptest.NewServer(server.New(server.Config{
		Chat:     newChat(t, repo, attachments, generator, delegate),
		Sessions: repo, Attachments: attachments, Profiles: profile.NewStoreRepository(storage.NewDir(vault)),
		StorageName: "Vault", Static: static, GoogleClientID: "client-id",
		Delegate: delegate, ClaudeSettings: delegate.Settings, Log: delegate.Log, Workspaces: delegate.Workspaces,
	}))
	t.Cleanup(srv.Close)
	return fixture{repo: repo, gen: gen, delegate: delegate, vault: vault, url: srv.URL}
}

func newChat(t *testing.T, repo session.Repository, attachments session.AttachmentStore, generator chat.Generator, delegate *fakeDelegate) *chat.Chat {
	t.Helper()
	c := chat.New(chat.Config{
		Runner: chat.Runner{
			Sessions: repo, Attachments: attachments, Delegate: delegate, Log: delegate.Log, Workspaces: delegate.Workspaces,
		},
		Generator: generator, Settings: delegate.Settings,
	})
	t.Cleanup(c.Close)
	return c
}

// newBucketFixture は、会話と添付をCloud Storageに保存するサーバーを起動する。
func newBucketFixture(t *testing.T, gen *fakeGenerator) (fixture, *storage.Bucket) {
	t.Helper()
	b := storagetest.NewBucket(t)
	repo := session.NewBucketRepository(b)
	delegate := newFakeDelegate(t, t.TempDir())
	attachments := session.NewBucketAttachmentStore(b)
	srv := httptest.NewServer(server.New(server.Config{
		Chat:     newChat(t, repo, attachments, gen, delegate),
		Sessions: repo, Attachments: attachments, Profiles: profile.NewStoreRepository(b),
		StorageName: "Cloud Storage", Notes: repo, Static: fstest.MapFS{},
		Delegate: delegate, ClaudeSettings: delegate.Settings, Log: delegate.Log, Workspaces: delegate.Workspaces,
	}))
	t.Cleanup(srv.Close)
	return fixture{repo: repo, gen: gen, delegate: delegate, url: srv.URL}, b
}

func (f fixture) createSession(t *testing.T) *session.Session {
	t.Helper()
	s := session.New(time.Now())
	require.NoError(t, f.repo.Create(t.Context(), s))
	return s
}

func do(t *testing.T, method, url, body string, header ...string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader(body))
	require.NoError(t, err)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	return res.StatusCode, res.Header, string(b)
}

func chatBody(id, text string) string {
	b, _ := json.Marshal(map[string]any{
		"id": id,
		"messages": []any{map[string]any{
			"id": "client-id", "role": "user",
			"parts": []any{map[string]any{"type": "text", "text": text}},
		}},
	})
	return string(b)
}

// events はSSE本文のdata行を取り出す。
func events(t *testing.T, body string) []string {
	t.Helper()
	var out []string
	for chunk := range strings.SplitSeq(strings.TrimSpace(body), "\n\n") {
		data, ok := strings.CutPrefix(chunk, "data: ")
		require.True(t, ok, "unexpected chunk %q", chunk)
		out = append(out, data)
	}
	return out
}

func TestStorage_Vault(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})
	status, _, body := do(t, "GET", f.url+"/api/storage", "")
	assert.Equal(t, 200, status)
	assert.JSONEq(t, `{"name":"Vault","exportsNotes":false}`, body)
	status, _, _ = do(t, "POST", f.url+"/api/sessions/"+f.createSession(t).ID+"/note", "")
	assert.Equal(t, 404, status, "いつも書き出しているため、求める必要がない")
}

func TestStorage_Bucket(t *testing.T) {
	f, b := newBucketFixture(t, &fakeGenerator{tokens: []string{"応答"}})
	status, _, body := do(t, "GET", f.url+"/api/storage", "")
	assert.Equal(t, 200, status)
	assert.JSONEq(t, `{"name":"Cloud Storage","exportsNotes":true}`, body)

	s := f.createSession(t)
	video := f.upload(t, s.ID, "動画.mp4", "0123456789")
	status, _, body = do(t, "POST", f.url+"/api/chat", chatBodyWithFiles(s.ID, "見て",
		filePart{MediaType: "video/mp4", Filename: "動画.mp4", URL: attachmentPath(s.ID, video)}))
	require.Equal(t, 200, status, body)

	t.Run("正常系: 動画の一部だけを返せる", func(t *testing.T) {
		status, header, body := do(t, "GET", f.url+attachmentPath(s.ID, video), "", "Range", "bytes=7-")
		assert.Equal(t, 206, status)
		assert.Equal(t, "789", body)
		assert.Equal(t, "bytes 7-9/10", header.Get("Content-Range"))
	})
	t.Run("異常系: 大きすぎる添付は、何も残さずに断る", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), "POST", f.url+"/api/sessions/"+s.ID+"/attachments?name=a.bin",
			io.LimitReader(zeros{}, 200<<20+1))
		require.NoError(t, err)
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = res.Body.Close()
		assert.Equal(t, 413, res.StatusCode)
		objects, err := b.List(t.Context(), "chats/attachments/"+s.ID)
		require.NoError(t, err)
		assert.Len(t, objects, 1)
	})
	t.Run("正常系: 求めたときにだけ、ノートを書き出す", func(t *testing.T) {
		status, _, body := do(t, "POST", f.url+"/api/sessions/"+s.ID+"/note", "")
		assert.Equal(t, 200, status)
		assert.JSONEq(t, `{"location":"gs://test/data/chats/`+s.ID+`.md"}`, body)
		note, err := b.Read(t.Context(), "chats/"+s.ID+".md")
		require.NoError(t, err)
		assert.Contains(t, string(note), "応答")
	})
	t.Run("異常系: 存在しない会話のノート", func(t *testing.T) {
		status, _, _ := do(t, "POST", f.url+"/api/sessions/20261226-120000-00000000/note", "")
		assert.Equal(t, 404, status)
	})
}

func TestSessions(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})

	status, _, body := do(t, "GET", f.url+"/api/sessions", "")
	assert.Equal(t, 200, status)
	assert.JSONEq(t, `[]`, body)

	status, _, body = do(t, "POST", f.url+"/api/sessions", "")
	require.Equal(t, 201, status)
	var created session.Session
	require.NoError(t, json.Unmarshal([]byte(body), &created))

	status, _, body = do(t, "PATCH", f.url+"/api/sessions/"+created.ID, `{"pinned":true}`)
	require.Equal(t, 200, status)
	assert.Contains(t, body, `"pinned":true`)

	status, _, body = do(t, "GET", f.url+"/api/sessions/"+created.ID, "")
	require.Equal(t, 200, status)
	assert.Contains(t, body, `"messages":[]`)

	_, _, body = do(t, "GET", f.url+"/api/sessions", "")
	assert.Contains(t, body, created.ID)
	assert.NotContains(t, body, "messages", "一覧に本文を含めないこと")
}

func TestSessions_Errors(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})
	s := f.createSession(t)
	tests := []struct {
		name, method, path, body string
		want                     int
	}{
		{"異常系: 存在しないセッションの取得", "GET", "/api/sessions/20261226-120000-00000000", "", 404},
		{"異常系: 存在しないセッションの更新", "PATCH", "/api/sessions/20261226-120000-00000000", `{"pinned":true}`, 404},
		{"異常系: pinnedがない更新", "PATCH", "/api/sessions/" + s.ID, `{}`, 400},
		{"異常系: 不正なJSON", "PATCH", "/api/sessions/" + s.ID, `{`, 400},
		{"異常系: 未定義のAPIはSPAに落とさない", "GET", "/api/unknown", "", 404},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, _, body := do(t, tt.method, f.url+tt.path, tt.body)
			assert.Equal(t, tt.want, status)
			assert.Contains(t, body, `"error"`)
		})
	}
}

func TestModel(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})
	status, _, body := do(t, "GET", f.url+"/api/model", "")
	assert.Equal(t, 200, status)
	assert.JSONEq(t, `{"name":"fake-model"}`, body)
}

func TestModel_WithoutLocalModel(t *testing.T) {
	f := newFixture(t, nil)
	status, _, body := do(t, "GET", f.url+"/api/model", "")
	assert.Equal(t, 200, status)
	assert.JSONEq(t, `{"name":""}`, body)
}

func TestChat_StreamsAISDKProtocolAndPersists(t *testing.T) {
	f := newFixture(t, &fakeGenerator{tokens: []string{"こん", "にちは\n"}})
	s := f.createSession(t)

	status, header, body := do(t, "POST", f.url+"/api/chat", chatBody(s.ID, "やあ"))

	require.Equal(t, 200, status)
	assert.Equal(t, "text/event-stream", header.Get("Content-Type"))
	assert.Equal(t, "v1", header.Get("X-Vercel-Ai-Ui-Message-Stream"))
	got := events(t, body)
	require.Len(t, got, 7)
	assert.JSONEq(t, `{"type":"start"}`, got[0])
	assert.JSONEq(t, `{"type":"text-start","id":"text"}`, got[1])
	assert.JSONEq(t, `{"type":"text-delta","id":"text","delta":"こん"}`, got[2])
	assert.JSONEq(t, `{"type":"text-delta","id":"text","delta":"にちは\n"}`, got[3])
	assert.JSONEq(t, `{"type":"text-end","id":"text"}`, got[4])
	assert.JSONEq(t, `{"type":"finish"}`, got[5])
	assert.Equal(t, "[DONE]", got[6])

	saved, err := f.repo.Get(t.Context(), s.ID)
	require.NoError(t, err)
	require.Len(t, saved.Messages, 2)
	assert.Equal(t, "やあ", saved.Messages[0].Content)
	assert.Equal(t, session.RoleAssistant, saved.Messages[1].Role)
	assert.Equal(t, "こんにちは\n", saved.Messages[1].Content)
	assert.Equal(t, "やあ", saved.Title)
}

func TestChat_PassesStoredHistoryToGenerator(t *testing.T) {
	f := newFixture(t, &fakeGenerator{tokens: []string{"応答"}})
	s := f.createSession(t)
	do(t, "POST", f.url+"/api/chat", chatBody(s.ID, "1回目"))
	do(t, "POST", f.url+"/api/chat", chatBody(s.ID, "2回目"))

	var contents []string
	for _, m := range f.gen.received {
		contents = append(contents, m.Content)
	}
	assert.Equal(t, []string{"1回目", "応答", "2回目"}, contents)
}

func TestChat_GeneratorError(t *testing.T) {
	f := newFixture(t, &fakeGenerator{tokens: []string{"途中"}, err: errors.New("secret detail")})
	s := f.createSession(t)

	_, _, body := do(t, "POST", f.url+"/api/chat", chatBody(s.ID, "やあ"))

	assert.Contains(t, body, `"type":"error"`)
	assert.NotContains(t, body, "secret detail")
	assert.NotContains(t, body, `"type":"finish"`)
	saved, err := f.repo.Get(t.Context(), s.ID)
	require.NoError(t, err)
	require.Len(t, saved.Messages, 2, "途中まで生成した応答は残すこと")
	assert.Equal(t, "途中", saved.Messages[1].Content)
}

func TestChat_CancelKeepsPartialResponse(t *testing.T) {
	f := newFixture(t, &fakeGenerator{tokens: []string{"途中"}, block: true})
	s := f.createSession(t)
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, "POST", f.url+"/api/chat", strings.NewReader(chatBody(s.ID, "やあ")))
	require.NoError(t, err)
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()

	buf, received := make([]byte, 1024), ""
	for !strings.Contains(received, "途中") {
		n, err := res.Body.Read(buf)
		require.NoError(t, err, "生成完了を待たずに逐次届くこと")
		received += string(buf[:n])
	}
	cancel()

	require.EventuallyWithT(t, func(c *assert.CollectT) {
		saved, err := f.repo.Get(context.Background(), s.ID)
		require.NoError(c, err)
		require.Len(c, saved.Messages, 2)
		assert.Equal(c, "途中", saved.Messages[1].Content)
	}, 2*time.Second, 10*time.Millisecond)
}

func TestChat_Errors(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})
	s := f.createSession(t)
	tests := []struct {
		name, body string
		want       int
	}{
		{"異常系: 不正なJSON", `{`, 400},
		{"異常系: メッセージなし", `{"id":"` + s.ID + `","messages":[]}`, 400},
		{"異常系: 空白だけの発言", chatBody(s.ID, "  \n"), 400},
		{"異常系: 末尾がユーザー発言ではない", `{"id":"` + s.ID + `","messages":[{"role":"assistant","parts":[{"type":"text","text":"x"}]}]}`, 400},
		{"異常系: 存在しないセッション", chatBody("20261226-120000-00000000", "やあ"), 404},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, _, body := do(t, "POST", f.url+"/api/chat", tt.body)
			assert.Equal(t, tt.want, status)
			assert.Contains(t, body, `"error"`)
		})
	}
	saved, err := f.repo.Get(t.Context(), s.ID)
	require.NoError(t, err)
	assert.Empty(t, saved.Messages)
}

func TestCrossOriginWriteIsRejected(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})
	status, _, _ := do(t, "POST", f.url+"/api/sessions", "", "Origin", "https://evil.example", "Sec-Fetch-Site", "cross-site")
	assert.Equal(t, 403, status)
}

func TestStatic(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})
	status, _, body := do(t, "GET", f.url+"/", "")
	assert.Equal(t, 200, status)
	assert.Contains(t, body, "app")
}
