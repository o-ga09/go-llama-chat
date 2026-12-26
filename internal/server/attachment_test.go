package server_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

type filePart struct {
	Type      string `json:"type"`
	MediaType string `json:"mediaType"`
	Filename  string `json:"filename"`
	URL       string `json:"url"`
}

func attachmentPath(sessionID, id string) string {
	return "/api/sessions/" + sessionID + "/attachments/" + id
}

func (f fixture) upload(t *testing.T, sessionID, name, content string) (id string) {
	t.Helper()
	status, _, body := do(t, "POST", f.url+"/api/sessions/"+sessionID+"/attachments?name="+url.QueryEscape(name), content)
	require.Equal(t, 201, status, body)
	var res struct{ ID string }
	require.NoError(t, json.Unmarshal([]byte(body), &res))
	require.NotEmpty(t, res.ID)
	return res.ID
}

func chatBodyWithFiles(id, text string, files ...filePart) string {
	parts := []any{}
	for _, file := range files {
		file.Type = "file"
		parts = append(parts, file)
	}
	if text != "" {
		parts = append(parts, map[string]any{"type": "text", "text": text})
	}
	b, _ := json.Marshal(map[string]any{"id": id, "messages": []any{map[string]any{"role": "user", "parts": parts}}})
	return string(b)
}

func TestAttachments_UploadSendAndView(t *testing.T) {
	f := newFixture(t, &fakeGenerator{tokens: []string{"応答"}})
	s := f.createSession(t)
	image := f.upload(t, s.ID, "猫.PNG", "0123456789")
	page := f.upload(t, s.ID, "page.html", "<script>")

	status, _, body := do(t, "POST", f.url+"/api/chat", chatBodyWithFiles(s.ID, "これは？",
		filePart{MediaType: "image/png", Filename: "猫.PNG", URL: attachmentPath(s.ID, image)},
		filePart{MediaType: "text/html", Filename: "page.html", URL: attachmentPath(s.ID, page)},
	))

	require.Equal(t, 200, status, body)
	want := []session.Attachment{
		{ID: image, Name: "猫.PNG", MediaType: "image/png"},
		{ID: page, Name: "page.html", MediaType: "text/html"},
	}
	saved, err := f.repo.Get(t.Context(), s.ID)
	require.NoError(t, err)
	require.Len(t, saved.Messages, 2)
	assert.Equal(t, "これは？", saved.Messages[0].Content)
	assert.Equal(t, want, saved.Messages[0].Attachments)
	require.NotEmpty(t, f.gen.received)
	assert.Equal(t, want, f.gen.received[0].Attachments, "添付があることを生成側にも伝えること")

	t.Run("正常系: 画像は画面内で表示できる", func(t *testing.T) {
		status, header, body := do(t, "GET", f.url+attachmentPath(s.ID, image), "")
		assert.Equal(t, 200, status)
		assert.Equal(t, "0123456789", body)
		assert.Equal(t, "image/png", header.Get("Content-Type"))
		assert.Equal(t, "nosniff", header.Get("X-Content-Type-Options"))
		assert.Equal(t, "inline; filename*=utf-8''%E7%8C%AB.PNG", header.Get("Content-Disposition"))
	})
	t.Run("正常系: 動画のシークのため、一部だけを返せる", func(t *testing.T) {
		status, header, body := do(t, "GET", f.url+attachmentPath(s.ID, image), "", "Range", "bytes=2-4")
		assert.Equal(t, 206, status)
		assert.Equal(t, "234", body)
		assert.Equal(t, "bytes 2-4/10", header.Get("Content-Range"))
	})
	t.Run("正常系: スクリプトを含みうる種類は開かずに保存させる", func(t *testing.T) {
		status, header, _ := do(t, "GET", f.url+attachmentPath(s.ID, page), "")
		assert.Equal(t, 200, status)
		assert.Equal(t, `attachment; filename=page.html`, header.Get("Content-Disposition"))
	})
}

func TestAttachments_OnlyFiles(t *testing.T) {
	f := newFixture(t, &fakeGenerator{tokens: []string{"応答"}})
	s := f.createSession(t)
	id := f.upload(t, s.ID, "資料.pdf", "%PDF")

	status, _, body := do(t, "POST", f.url+"/api/chat", chatBodyWithFiles(s.ID, "",
		filePart{MediaType: "application/pdf", Filename: "資料.pdf", URL: attachmentPath(s.ID, id)}))

	require.Equal(t, 200, status, body)
	saved, err := f.repo.Get(t.Context(), s.ID)
	require.NoError(t, err)
	assert.Equal(t, "資料.pdf", saved.Title)
	assert.Empty(t, saved.Messages[0].Content)
}

func TestAttachments_Errors(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})
	s, other := f.createSession(t), f.createSession(t)
	unsent := f.upload(t, s.ID, "a.png", "x")
	foreign := f.upload(t, other.ID, "b.png", "x")
	const missingSession = "20261226-120000-00000000"
	chatWith := func(url string) string {
		return chatBodyWithFiles(s.ID, "これは？", filePart{MediaType: "image/png", Filename: "a.png", URL: url})
	}
	tests := []struct {
		name, method, path, body string
		want                     int
	}{
		{"異常系: 存在しない会話へのアップロード", "POST", "/api/sessions/" + missingSession + "/attachments?name=a.png", "x", 404},
		{"異常系: 存在しない会話の添付の取得", "GET", attachmentPath(missingSession, unsent), "", 404},
		{"異常系: まだ発言に含まれない添付の取得", "GET", attachmentPath(s.ID, unsent), "", 404},
		{"異常系: 存在しない添付の送信", "POST", "/api/chat", chatWith(attachmentPath(s.ID, "0123456789abcdef.png")), 400},
		{"異常系: 別の会話の添付の送信", "POST", "/api/chat", chatWith(attachmentPath(other.ID, foreign)), 400},
		{"異常系: 外部のURLの送信", "POST", "/api/chat", chatWith("https://evil.example/a.png"), 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, _, body := do(t, tt.method, f.url+tt.path, tt.body)
			assert.Equal(t, tt.want, status)
			assert.Contains(t, body, `"error"`)
		})
	}
	saved, err := f.repo.Get(t.Context(), s.ID)
	require.NoError(t, err)
	assert.Empty(t, saved.Messages)
}

// zeros は、メモリを使わずに大きな内容を作る。
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestAttachments_TooLarge(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})
	s := f.createSession(t)
	req, err := http.NewRequestWithContext(t.Context(), "POST", f.url+"/api/sessions/"+s.ID+"/attachments?name=a.mp4",
		io.LimitReader(zeros{}, 200<<20+1))
	require.NoError(t, err)

	res, err := http.DefaultClient.Do(req)

	require.NoError(t, err)
	defer func() { _ = res.Body.Close() }()
	assert.Equal(t, 413, res.StatusCode)
}
