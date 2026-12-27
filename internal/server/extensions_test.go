package server_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/claude"
)

func TestExtensions(t *testing.T) {
	f := newFixture(t, &fakeGenerator{})
	api := f.url + "/api/claude/extensions"
	list := func(body string) (l claude.ExtensionList) {
		require.NoError(t, json.Unmarshal([]byte(body), &l), body)
		return l
	}
	status, _, body := do(t, "GET", api, "")
	assert.Equal(t, 200, status)
	assert.JSONEq(t, `{"registered":[],"copied":[]}`, body)

	// 読み込んだものを、そのまま登録できる。
	status, _, draft := do(t, "POST", api+"/read?kind=skill&name=SKILL.md", "---\nname: minutes\ndescription: 議事録\nmodel: opus\n---\n手順")
	require.Equal(t, 200, status, draft)
	status, _, body = do(t, "POST", api, draft)
	require.Equal(t, 201, status, body)
	want := claude.Extension{Kind: claude.KindSkill, Name: "minutes", Description: "議事録", Options: "model: opus", Content: "手順", Files: []claude.ExtensionFile{}}
	assert.Equal(t, []claude.Extension{want}, list(body).Registered)
	status, _, body = do(t, "POST", api, draft)
	assert.Equal(t, 409, status)
	assert.Contains(t, body, "同じ名前")

	want.Name, want.Content = "notes", "新しい手順"
	changed, err := json.Marshal(want)
	require.NoError(t, err)
	status, _, body = do(t, "PUT", api+"/skill/minutes", string(changed))
	require.Equal(t, 200, status, body)
	assert.Equal(t, []claude.Extension{want}, list(body).Registered)
	status, _, _ = do(t, "PUT", api+"/skill/minutes", string(changed))
	assert.Equal(t, 404, status)

	for name, tt := range map[string]struct {
		method, path, body string
		status             int
	}{
		"入力の誤り":     {"POST", "", `{"kind":"skill"}`, 400},
		"JSONではない":  {"POST", "", `x`, 400},
		"大きすぎる":     {"POST", "/read?kind=skill&name=a.zip", strings.Repeat("x", 9<<20), 413},
		"読めないファイル":  {"POST", "/read?kind=skill&name=a.zip", "x", 400},
		"登録していないもの": {"DELETE", "/skill/minutes", "", 404},
	} {
		t.Run(name, func(t *testing.T) {
			status, _, body := do(t, tt.method, api+tt.path, tt.body)
			assert.Equal(t, tt.status, status, body)
		})
	}

	status, _, body = do(t, "DELETE", api+"/skill/notes", "")
	assert.Equal(t, 200, status)
	assert.Empty(t, list(body).Registered)
}
