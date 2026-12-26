package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

func TestCommandName(t *testing.T) {
	tests := []struct{ name, text, want string }{
		{"正常系: 引数がない", "/compact", "compact"},
		{"正常系: 引数がある", "/review 12\n詳しく", "review"},
		{"正常系: 前後の空白を除く", " \n/review ", "review"},
		{"正常系: プラグインとMCPのコマンド", "/vercel:deploy prod", "vercel:deploy"},
		{"正常系: 日本語の名前", "/議事録 今日", "議事録"},
		{"正常系: パス", "/work/data.csv を読んで", ""},
		{"正常系: 途中にある", "次は /review", ""},
		{"正常系: 記号だけ", "/ や", ""},
		{"正常系: 普通の発言", "こんにちは", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { assert.Equal(t, tt.want, CommandName(tt.text)) })
	}
}

// echoScript は、受け取った発言を1つずつ .requests に残して答える。
const echoScript = `while read -r request; do
  echo "$request" >> .requests
  echo '{"type":"system","subtype":"init","model":"claude-opus-5-6","session_id":"claude-1"}'
  case "$request" in *shouldQuery*) echo '{"type":"result","is_error":false,"result":""}'; continue ;; esac
  echo '{"type":"result","is_error":false,"result":"できました"}'
done
`

func TestRun_SendsCommandsWithoutPrefix(t *testing.T) {
	requests := func(t *testing.T, c *Client) []string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(c.Workspaces.root, sessionID, ".requests"))
		require.NoError(t, err)
		return strings.Split(strings.TrimSpace(string(data)), "\n")
	}

	t.Run("正常系: 伝えておくことは、コマンドより先に別の発言で渡す", func(t *testing.T) {
		c := newTestClient(t, echoScript)
		task := manualTask("/review 12")
		task.Context, task.Resume = "これまでの会話", "claude-0"

		result, err := c.Run(t.Context(), task, func(Event) {})

		require.NoError(t, err)
		assert.Equal(t, "できました", result.Reply, "前提への返事を、結果と間違えないこと")
		sent := requests(t, c)
		require.Len(t, sent, 2)
		assert.JSONEq(t, `{"type":"user","shouldQuery":false,"message":{"role":"user","content":[{"type":"text","text":"（環境を作り直しました。前に作ったファイルと、追加で入れたソフトは消えています）\n\nこれまでの会話"}]}}`, sent[0])
		assert.JSONEq(t, `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"/review 12"}]}}`, sent[1])
	})

	t.Run("正常系: 伝えておくことがなければ、コマンドだけを渡す", func(t *testing.T) {
		c := newTestClient(t, echoScript)
		_, err := c.Run(t.Context(), manualTask("/review 12"), func(Event) {})
		require.NoError(t, err)
		assert.Len(t, requests(t, c), 1)
	})
}

func TestCommands(t *testing.T) {
	c := newTestClient(t, echoScript)
	list, err := c.Commands(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, CommandList{Commands: []Command{}}, list, "まだ起動していない")

	_, err = c.Run(t.Context(), manualTask("やって"), func(Event) {})
	require.NoError(t, err)

	want := []Command{
		{Name: "compact", Description: "会話を縮める"},
		{Name: "review", Description: "レビューする", ArgumentHint: "[PR]"},
	}
	list, err = c.Commands(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, CommandList{Commands: want, Ready: true}, list, "使えないコマンドは含めないこと")
	repository := &session.CodeRepository{GitHub: "o-ga09/app"}
	list, err = c.Commands(t.Context(), repository)
	require.NoError(t, err)
	assert.Equal(t, CommandList{Commands: want}, list, "確かめていないリポジトリでは、共通のものを返すこと")

	c.saveCommands(repository, []reportedCommand{{Command: Command{Name: "deploy", Description: strings.Repeat("あ", 300)}}})
	list, err = c.Commands(t.Context(), &session.CodeRepository{GitHub: "o-ga09/app", Tree: "tree-1"})
	require.NoError(t, err)
	assert.True(t, list.Ready)
	require.Len(t, list.Commands, 1)
	assert.Equal(t, strings.Repeat("あ", maxCommandDescription)+"…", list.Commands[0].Description)
}

func TestWarm_ReportsCommands(t *testing.T) {
	c := newTestClient(t, echoScript)
	writeFiles(t, c.configDir, map[string]string{credentialsFile: claudeLogin})
	require.NoError(t, c.Warm(t.Context(), "", "", nil))
	require.Eventually(t, func() bool {
		list, err := c.Commands(t.Context(), nil)
		return err == nil && list.Ready
	}, 10*time.Second, 20*time.Millisecond, "依頼を送る前に分かること")
}

func TestCheckCommand(t *testing.T) {
	c := newTestClient(t, echoScript)
	for _, text := range []string{"/clear", "/new 名前", "/model opus", "/loop 5m /review"} {
		var taskErr *TaskError
		require.ErrorAs(t, c.CheckCommand(t.Context(), nil, text), &taskErr, text)
		assert.Contains(t, taskErr.Message, "このアプリでは使えません")
	}
	for _, text := range []string{"/review", "/unknown", "/clear/a", "clear"} {
		assert.NoError(t, c.CheckCommand(t.Context(), nil, text), text)
	}
	c.saveCommands(nil, []reportedCommand{{Command: Command{Name: "new"}}, {Command: Command{Name: "clear"}, Builtin: true}})
	assert.NoError(t, c.CheckCommand(t.Context(), nil, "/new"), "利用者が作ったコマンドは使えること")
	assert.Error(t, c.CheckCommand(t.Context(), nil, "/clear"))
}
