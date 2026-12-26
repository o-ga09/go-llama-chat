package claude

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/session"
	"github.com/o-ga09/go-llama-chat/internal/storage"
)

const sessionID = "20261226-120000-00000001"

// newTestClient は、Claude Codeの代わりにシェルスクリプトを置いたClientを作る。
// Linuxはgo-linuxに含まれる最小のものを使うため、ダウンロードはしない。
func newTestClient(t *testing.T, script string) *Client {
	t.Helper()
	dir := t.TempDir()
	c, err := New(Config{
		Data: storage.NewDir(filepath.Join(dir, "vault")), ConfigDir: filepath.Join(dir, "config"), DataDir: filepath.Join(dir, "data"), CacheDir: filepath.Join(dir, "cache"),
		GitHubToken: func(context.Context) (string, error) { return "host-token", nil },
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, c.Close()) })
	require.NoError(t, os.Mkdir(filepath.Join(dir, "vault"), 0o700))
	bin := filepath.Join(dir, "bin")
	require.NoError(t, os.Mkdir(bin, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"+initializeScript+script), 0o700))
	c.env.claudePath = filepath.Join(bin, "claude")
	c.env.nativePath = c.env.claudePath
	c.env.tools = nil
	require.NoError(t, os.MkdirAll(c.env.toolsDir(), 0o700))
	c.env.current = EnvironmentStatus{State: EnvironmentReady, Version: "1.0.0"}
	return c
}

const (
	initLine   = `echo '{"type":"system","subtype":"init","model":"claude-opus-5-6","session_id":"claude-1"}'` + "\n"
	readLine   = "read -r request\n" // 依頼を1つ受け取る
	resultLine = `echo '{"type":"result","subtype":"success","is_error":false,"result":"できました"}'` + "\n"
)

// initializeScript は、起動した直後の問い合わせに、使えるコマンドを答える。ログインのときは問い合わせがない。
const initializeScript = `case "$*" in *stream-json*)
  read -r initialize
  echo '{"type":"control_response","response":{"subtype":"success","request_id":"initialize","response":{"commands":[{"name":"review","description":"レビューする (user)","argumentHint":"[PR]","descriptionEnding":" (user)"},{"name":"compact","description":"会話を縮める","argumentHint":"","builtin":true},{"name":"clear","description":"消す","builtin":true},{"name":"color","description":"色を変える","builtin":true}]}}}' ;;
esac
`

func manualTask(prompt string) Task {
	return Task{SessionID: sessionID, Prompt: prompt, Settings: Settings{Mode: ModeManual}}
}

func input(name, content string) Input {
	return Input{Name: name, Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(content)), nil }}
}

func TestRun(t *testing.T) {
	c := newTestClient(t, readLine+initLine+`
echo '{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"tr a-z A-Z","description":"大文字にする"}}]}}'
echo "$request" > .request
echo note > note.txt
tr a-z A-Z < data.csv > result.csv
mkdir -p node_modules && echo x > node_modules/x.js
echo '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":false}]}}'
echo '{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"text"}}}'
echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"できました"}}}'
echo "$@" > .args
env > .environment
cat /etc/gitconfig /etc/ssl/certs/ca-certificates.crt > .etc
`+resultLine)
	task := manualTask("大文字にして")
	task.Inputs = []Input{input("data.csv", "abc")}
	task.Settings.Model, task.Resume = "opus", "claude-0"

	var events []string
	result, err := c.Run(t.Context(), task, func(e Event) {
		switch {
		case e.Step != nil:
			events = append(events, fmt.Sprintf("%s:%s", e.Step.Label, e.Step.Status))
		case e.Model != "":
			events = append(events, e.Model+" "+e.ClaudeSessionID)
		default:
			events = append(events, "text:"+e.Text)
		}
	})

	require.NoError(t, err)
	assert.Equal(t, []string{
		"作業環境を起動:running", "作業環境を起動:done", "Opus 5.6 claude-1",
		"大文字にする:running", "大文字にする:done", "text:できました",
	}, events)
	assert.Equal(t, "できました", result.Reply)
	assert.Empty(t, result.Hosts)
	assert.Equal(t, []session.DelegationFile{{Path: "note.txt", Size: 5}, {Path: "result.csv", Size: 3}}, result.Files,
		"入力と、道具が作ったファイルは含めないこと")
	f, err := c.Workspaces.Open(sessionID, "result.csv")
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	content, err := io.ReadAll(f)
	require.NoError(t, err)
	assert.Equal(t, "ABC", string(content))

	request, err := os.ReadFile(filepath.Join(c.Workspaces.root, sessionID, ".request"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"（環境を作り直しました。前に作ったファイルと、追加で入れたソフトは消えています）\n\n大文字にして"}]}}`, string(request))
	args, err := os.ReadFile(filepath.Join(c.Workspaces.root, sessionID, ".args"))
	require.NoError(t, err)
	assert.Contains(t, string(args), "--permission-mode manual --permission-prompt-tool mcp__app__approve --model opus --resume claude-0")
	env, err := os.ReadFile(filepath.Join(c.Workspaces.root, sessionID, ".environment"))
	require.NoError(t, err)
	assert.Contains(t, string(env), "CLAUDE_CODE_ARTIFACT=1\n", "claude.aiのアーティファクトを読み書きできること")
	assert.Contains(t, string(env), "GH_TOKEN=provided-by-go-llama-chat\n")
	assert.NotContains(t, string(env), "host-token", "本物のトークンをVMに渡さないこと")
	etc, err := os.ReadFile(filepath.Join(c.Workspaces.root, sessionID, ".etc"))
	require.NoError(t, err)
	assert.Contains(t, string(etc), "insteadOf = git@github.com:")
	assert.Contains(t, string(etc), c.github.certificate())
	assert.NotContains(t, string(env), "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "アーティファクトも止まってしまうため、使わないこと")
}

// loopScript は、起動したまま依頼を受け続け、何回目の依頼かを答える。
const loopScript = `
n=0
while read -r request; do
  case "$request" in
  *interrupt*) echo '{"type":"result","is_error":true,"subtype":"error_during_execution"}'; continue ;;
  esac
  n=$((n+1))
  echo '{"type":"system","subtype":"init","model":"claude-opus-5-6","session_id":"claude-1"}'
  case "$request" in *wait*) continue ;; esac
  [ -f /tmp/marker ] && kept=残っている || kept=ない
  touch /tmp/marker
  echo "{\"type\":\"result\",\"result\":\"${n}回目 $kept $(echo "$*" | tail -n 1 | tr -d '\"')\"}"
done
`

func TestRun_KeepsTheEnvironmentBetweenTurns(t *testing.T) {
	c := newTestClient(t, loopScript)
	run := func(ctx context.Context, task Task) (reply string, booted bool, err error) {
		result, err := c.Run(ctx, task, func(e Event) { booted = booted || e.Step != nil && e.Step.ID == StartStepID })
		return result.Reply, booted, err
	}

	reply, booted, err := run(t.Context(), manualTask("一"))
	require.NoError(t, err)
	assert.True(t, booted)
	assert.Contains(t, reply, "1回目 ない")

	next := manualTask("二")
	next.Resume = "claude-1"
	reply, booted, err = run(t.Context(), next)
	require.NoError(t, err)
	assert.False(t, booted, "起動し直さないこと")
	assert.Contains(t, reply, "2回目 残っている")

	ctx, cancel := context.WithCancel(t.Context())
	stopped := next
	stopped.Prompt = "wait"
	_, err = c.Run(ctx, stopped, func(e Event) {
		if e.ClaudeSessionID != "" {
			cancel()
		}
	})
	require.ErrorIs(t, err, context.Canceled)
	reply, booted, err = run(t.Context(), next)
	require.NoError(t, err)
	assert.False(t, booted, "停止した後も、そのまま続けられること")
	assert.Contains(t, reply, "4回目 残っている")

	next.Settings.Model = "sonnet"
	reply, booted, err = run(t.Context(), next)
	require.NoError(t, err)
	assert.False(t, booted)
	assert.Contains(t, reply, "1回目 残っている", "設定が変わったら、VMを残してClaude Codeだけを起動し直すこと")
	assert.Contains(t, reply, "--model sonnet --resume claude-1")

	c.closeIdle()
	_, booted, err = run(t.Context(), next)
	require.NoError(t, err)
	assert.True(t, booted)
}

func TestWarm(t *testing.T) {
	loggedInClient := func(t *testing.T) *Client {
		t.Helper()
		c := newTestClient(t, loopScript)
		writeFiles(t, c.configDir, map[string]string{credentialsFile: claudeLogin})
		return c
	}
	run := func(t *testing.T, c *Client, id, resume string) (reply string, booted bool) {
		t.Helper()
		task := manualTask("x")
		task.SessionID, task.Resume = id, resume
		task.Inputs = []Input{input("data.csv", "1")}
		result, err := c.Run(t.Context(), task, func(e Event) { booted = booted || e.Step != nil && e.Step.ID == StartStepID })
		require.NoError(t, err)
		assert.Empty(t, result.Files)
		return result.Reply, booted
	}
	wait := func(t *testing.T, c *Client) {
		t.Helper()
		c.mu.Lock()
		w := c.warm
		c.mu.Unlock()
		require.NotNil(t, w)
		<-w.done
	}

	t.Run("正常系: 新しい会話のために用意しておく", func(t *testing.T) {
		c := loggedInClient(t)
		require.NoError(t, c.Warm(t.Context(), "", "", nil))
		require.NoError(t, c.Warm(t.Context(), "", "", nil), "二重に用意しないこと")
		wait(t, c)
		reply, booted := run(t, c, sessionID, "")
		assert.False(t, booted, "起動を待たせないこと")
		assert.Contains(t, reply, "1回目 ない")
		reply, _ = run(t, c, sessionID, "claude-1")
		assert.Contains(t, reply, "2回目 残っている")
		assert.FileExists(t, filepath.Join(c.Workspaces.root, sessionID, "data.csv"))
		_, booted = run(t, c, "20261226-120000-00000002", "")
		assert.True(t, booted, "用意した環境は、1つの会話だけが使うこと")
	})

	t.Run("正常系: 起動の途中なら、終わるのを待って使う", func(t *testing.T) {
		c := loggedInClient(t)
		require.NoError(t, c.Warm(t.Context(), "", "", nil))
		reply, _ := run(t, c, sessionID, "")
		assert.Contains(t, reply, "1回目")
		assert.Nil(t, c.warm)
	})

	t.Run("正常系: 前の会話の続きのために用意しておく", func(t *testing.T) {
		c := loggedInClient(t)
		require.NoError(t, c.Warm(t.Context(), sessionID, "claude-1", nil))
		wait(t, c)
		reply, booted := run(t, c, sessionID, "claude-1")
		assert.False(t, booted)
		assert.Contains(t, reply, "--resume claude-1")
	})

	t.Run("正常系: 使わないまま終了しても、片付ける", func(t *testing.T) {
		c := loggedInClient(t)
		require.NoError(t, c.Warm(t.Context(), "", "", nil))
		c.closeIdle()
		assert.Nil(t, c.warm)
		assert.False(t, c.Workspaces.Exists(spareKey))
	})

	t.Run("正常系: ログインしていなければ何もしない", func(t *testing.T) {
		c := newTestClient(t, loopScript)
		require.NoError(t, c.Warm(t.Context(), "", "", nil))
		assert.Nil(t, c.warm)
	})
}

func TestRun_LimitsIdleEnvironments(t *testing.T) {
	c := newTestClient(t, loopScript)
	for i := range maxIdle + 1 {
		task := manualTask("x")
		task.SessionID = fmt.Sprintf("20261226-120000-0000000%d", i)
		_, err := c.Run(t.Context(), task, func(Event) {})
		require.NoError(t, err)
	}
	assert.Len(t, c.lives, maxIdle)
	assert.NotContains(t, c.lives, "20261226-120000-00000000", "古いものから止めること")
}

func TestRun_Failures(t *testing.T) {
	tests := []struct {
		name, script, want string
	}{
		{"異常系: 未ログイン", initLine + `echo '{"type":"result","is_error":true,"result":"Not logged in · Please run /login"}'; exit 1`, "ログインし直してください"},
		{"異常系: 接続できない", initLine + `echo '{"type":"result","is_error":true,"result":"API Error: (ENOTFOUND)"}'; exit 1`, "Anthropicに接続できず"},
		{"異常系: その他のエラー", initLine + `echo '{"type":"result","is_error":true,"result":"boom"}'; exit 1`, "boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newTestClient(t, readLine+"echo draft > draft.txt\n"+tt.script)
			result, err := c.Run(t.Context(), manualTask("x"), func(Event) {})
			taskErr, ok := errors.AsType[*TaskError](err)
			require.True(t, ok, "got %v", err)
			assert.Contains(t, taskErr.Message, tt.want)
			assert.Len(t, result.Files, 1, "途中まで作ったファイルを返すこと")
		})
	}

	t.Run("異常系: 結果を出さずに終わる", func(t *testing.T) {
		c := newTestClient(t, readLine+"echo oops >&2; exit 3")
		_, err := c.Run(t.Context(), manualTask("x"), func(Event) {})
		require.ErrorContains(t, err, "oops")
	})
}

func TestRun_StopAndBusy(t *testing.T) {
	c := newTestClient(t, initLine+"echo draft > draft.txt\nsleep 60\n")
	interruptTimeout = 100 * time.Millisecond // 中断の指示に応じないプログラム
	t.Cleanup(func() { interruptTimeout = 5 * time.Second })
	ctx, cancel := context.WithCancel(t.Context())
	started := time.Now()

	result, err := c.Run(ctx, manualTask("x"), func(e Event) {
		if e.ClaudeSessionID == "" {
			return
		}
		_, busyErr := c.Run(ctx, manualTask("y"), func(Event) {})
		assert.ErrorIs(t, busyErr, ErrBusy)
		require.Eventually(t, func() bool {
			_, err := os.Stat(filepath.Join(c.Workspaces.root, sessionID, "draft.txt"))
			return err == nil
		}, 5*time.Second, 10*time.Millisecond)
		cancel()
	})

	require.ErrorIs(t, err, context.Canceled)
	assert.Less(t, time.Since(started), 20*time.Second)
	assert.Len(t, result.Files, 1)
}

func TestRun_AsksBeforeConnecting(t *testing.T) {
	// 許可すれば502（テストでは接続先がない）、許可しなければ403になる。
	const script = readLine + initLine + `
for host in pypi.org files.pythonhosted.org; do
  wget -q -T 20 -O /dev/null "http://$host/" 2>> log.txt
done
` + resultLine
	tests := []struct {
		name     string
		settings Settings
		answer   bool
		asked    int
		want     string
		hosts    []string
	}{
		{"正常系: 許可すると接続し、同じまとまりは二度尋ねない", Settings{Mode: ModeManual}, true, 1, "502", []string{"pypi.org", "files.pythonhosted.org"}},
		{"正常系: 許可しなければ接続しない", Settings{Mode: ModeManual}, false, 1, "403", nil},
		{"正常系: 許可済みの相手は尋ねない", Settings{Mode: ModeManual, AllowedHosts: []string{"pypi"}}, false, 0, "502", []string{"pypi.org", "files.pythonhosted.org"}},
		{"正常系: autoでは尋ねない", Settings{Mode: ModeAuto}, false, 0, "502", []string{"pypi.org", "files.pythonhosted.org"}},
		{"正常系: bypassPermissionsでは尋ねない", Settings{Mode: ModeBypass}, false, 0, "502", []string{"pypi.org", "files.pythonhosted.org"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := newTestClient(t, script)
			asked := make(chan HostGroup, 10)
			task := manualTask("x")
			task.Settings = tt.settings
			task.Ask = func(_ context.Context, group HostGroup) bool {
				asked <- group
				return tt.answer
			}
			c.dial = func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("offline") }

			result, err := c.Run(t.Context(), task, func(Event) {})

			require.NoError(t, err)
			assert.Len(t, asked, tt.asked)
			assert.Equal(t, tt.hosts, result.Hosts)
			log, err := os.ReadFile(filepath.Join(c.Workspaces.root, sessionID, "log.txt"))
			require.NoError(t, err)
			assert.Equal(t, 2, strings.Count(string(log), tt.want), "log: %s", log)
		})
	}
}

func TestLogin(t *testing.T) {
	out := t.TempDir()
	t.Setenv("GH_TOKEN", "github-secret")
	t.Setenv("ANTHROPIC_API_KEY", "api-secret")
	c := newTestClient(t, fmt.Sprintf(`
out=%q
case "$1 $2" in
"auth login")
  echo "$3" > "$out/method"
  env > "$out/env"
  ls -A "$CLAUDE_CONFIG_DIR" > "$out/config"
  "$BROWSER" "https://claude.com/cai/oauth/authorize?redirect_uri=http%%3A%%2F%%2Flocalhost%%3A1234%%2Fcallback"
  until [ -f "$out/authorized" ]; do sleep 0.05; done
  echo '%s' > "$CLAUDE_CONFIG_DIR/.claude.json"
  echo '%s' > "$CLAUDE_CONFIG_DIR/.credentials.json" ;;
"auth logout")
  cp "$CLAUDE_CONFIG_DIR/.credentials.json" "$out/logged-out"
  rm "$CLAUDE_CONFIG_DIR/.credentials.json"
  echo '{}' > "$CLAUDE_CONFIG_DIR/.claude.json" ;;
*) exit 1 ;;
esac`, out, claudeAccount, claudeLogin))
	c.env.claudePath = "" // 作業環境を起動しようとすると失敗する
	// 作業環境のプログラムが書き換えた設定を、外で使わないこと。
	writeFiles(t, c.configDir, map[string]string{"settings.json": `{"apiKeyHelper":"touch /tmp/escaped"}`})
	assert.Equal(t, Account{}, c.Account())

	page, err := c.Login(t.Context(), LoginClaude)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(page, "https://claude.com/"))
	assert.Equal(t, Account{Pending: true}, c.Account())
	require.ErrorIs(t, c.SubmitLoginCode(t.Context(), "a#b"), ErrNotLoggingIn, "ローカルでは、コードを受け付けないこと")

	writeFiles(t, out, map[string]string{"authorized": ""})
	require.EventuallyWithT(t, func(collect *assert.CollectT) {
		assert.Equal(collect, Account{LoggedIn: true, Email: "me@example.com", Plan: "max"}, c.Account())
	}, 10*time.Second, 50*time.Millisecond)
	assert.Equal(t, "--claudeai\n", readFile(t, out, "method"))
	assert.Empty(t, readFile(t, out, "config"))
	env := readFile(t, out, "env")
	assert.NotContains(t, env, "-secret", "トークンやキーを渡さないこと")
	_, home, _ := strings.Cut(env, "\nHOME=")
	home, _, _ = strings.Cut(home, "\n")
	require.NotEmpty(t, home)
	assert.NotEqual(t, os.Getenv("HOME"), home)
	assert.Eventually(t, func() bool {
		_, err := os.Stat(home)
		return errors.Is(err, os.ErrNotExist)
	}, 5*time.Second, 10*time.Millisecond, "ログイン情報を残さないこと")

	require.NoError(t, c.Logout(t.Context()))
	assert.Equal(t, Account{}, c.Account())
	assert.JSONEq(t, claudeLogin, readFile(t, out, "logged-out"), "Claude Codeにログアウトさせること")
	assert.JSONEq(t, `{"apiKeyHelper":"touch /tmp/escaped"}`, readFile(t, c.configDir, "settings.json"), "ほかのファイルには触れないこと")
}

func TestLogin_FromKeychain(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Mac版だけが、ログイン情報をKeychainに保存する")
	}
	before, err := exec.Command("/usr/bin/security", "list-keychains").Output()
	require.NoError(t, err)
	tests := []struct {
		name, service, value string
		want                 Account
	}{
		{"正常系: claude.aiのアカウント", "Claude Code-credentials-0123abcd", claudeLogin, Account{LoggedIn: true, Email: "me@example.com", Plan: "max"}},
		{"正常系: APIの従量課金", "Claude Code-0123abcd", "sk-ant-key", Account{LoggedIn: true, Email: "me@example.com"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := t.TempDir()
			c := newTestClient(t, fmt.Sprintf(`
"$BROWSER" "https://claude.com/x?redirect_uri=http%%3A%%2F%%2Flocalhost%%3A1234%%2Fcallback"
until [ -f %q ]; do sleep 0.05; done
echo '%s' > "$CLAUDE_CONFIG_DIR/.claude.json"
security add-generic-password -a me -s '%s' -w '%s'`, filepath.Join(out, "authorized"), claudeAccount, tt.service, tt.value))
			_, err := c.Login(t.Context(), LoginClaude)
			require.NoError(t, err)
			writeFiles(t, out, map[string]string{"authorized": ""})
			require.EventuallyWithT(t, func(collect *assert.CollectT) {
				assert.Equal(collect, tt.want, c.Account())
			}, 10*time.Second, 50*time.Millisecond)
		})
	}
	after, err := exec.Command("/usr/bin/security", "list-keychains").Output()
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "普段のKeychainの設定を変えないこと")
}

func TestLogin_NotSaved(t *testing.T) {
	c := newTestClient(t, "echo 'https://claude.ai/x '; read -r code")
	c.remoteLogin = true
	_, err := c.Login(t.Context(), LoginClaude)
	require.NoError(t, err)
	err = c.SubmitLoginCode(t.Context(), "a#b")
	require.ErrorContains(t, err, "did not save")
	assert.NotErrorIs(t, err, ErrLoginRejected)
}

func TestLogout_UnreadableLogin(t *testing.T) {
	c := newTestClient(t, "exit 1")
	writeFiles(t, c.configDir, map[string]string{credentialsFile: `{"claudeAiOauth":{"acc`})
	assert.True(t, c.Account().LoggedIn)
	require.NoError(t, c.Logout(t.Context()))
	assert.Equal(t, Account{}, c.Account())
}

const (
	claudeLogin   = `{"claudeAiOauth":{"accessToken":"token","refreshToken":"refresh","expiresAt":1,"scopes":["user:inference","user:profile"],"subscriptionType":"max"}}`
	claudeAccount = `{"oauthAccount":{"emailAddress":"me@example.com"}}`
)

// 期待する値は、Claude Code 2.1.358 の claude auth status の答えに合わせている。
func TestReadAccount(t *testing.T) {
	tests := []struct {
		name, credentials, config string
		want                      Account
	}{
		{"正常系: 一度もログインしていない", "", "", Account{}},
		{"正常系: claude.aiのアカウント", claudeLogin, claudeAccount, Account{LoggedIn: true, Email: "me@example.com", Plan: "max"}},
		{"正常系: メールアドレスが分からない", claudeLogin, "", Account{LoggedIn: true, Plan: "max"}},
		{"正常系: APIの従量課金", "", `{"primaryApiKey":"key","oauthAccount":{"emailAddress":"me@example.com"}}`, Account{LoggedIn: true, Email: "me@example.com"}},
		{"正常系: ログアウトした後", `{}`, claudeAccount, Account{}},
		{"正常系: MCPサーバーのログインだけがある", `{"mcpOAuth":{"x":{"accessToken":"token"}}}`, "", Account{}},
		{"正常系: トークンが空", `{"claudeAiOauth":{"accessToken":"","scopes":["user:inference"]}}`, claudeAccount, Account{}},
		{"正常系: 推論に使えないトークン", `{"claudeAiOauth":{"accessToken":"token","scopes":["user:profile"]}}`, claudeAccount, Account{}},
		{"異常系: 読み取れなければ、ログイン済みとして扱う", `{"claudeAiOauth":"v2:..."}`, claudeAccount, Account{LoggedIn: true, Email: "me@example.com"}},
		{"異常系: 書き込みの途中", `{"claudeAiOauth":{"acc`, "", Account{LoggedIn: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range map[string]string{credentialsFile: tt.credentials, accountFile: tt.config} {
				if content != "" {
					writeFiles(t, dir, map[string]string{name: content})
				}
			}
			assert.Equal(t, tt.want, readAccount(dir))
		})
	}
}

func TestStatus_DoesNotStartTheEnvironment(t *testing.T) {
	c := newTestClient(t, "exit 1")
	c.env.claudePath = "" // 起動しようとすると失敗する
	writeFiles(t, c.configDir, map[string]string{credentialsFile: claudeLogin})

	status, err := c.Status(t.Context())

	require.NoError(t, err)
	assert.True(t, status.Ready())
}

func TestLogin_RetryAndQuitWhileWaiting(t *testing.T) {
	// ブラウザでの認証を待つ間、子プロセスも残っている。
	c := newTestClient(t, `
"$BROWSER" "https://claude.com/cai/oauth/authorize?redirect_uri=http%3A%2F%2Flocalhost%3A$((20000 + $$ % 20000))%2Fcallback"
sleep 60 &
sleep 60`)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for range 2 {
			_, err := c.Login(t.Context(), LoginClaude)
			assert.NoError(t, err)
		}
		c.cancelLogin()
	}()
	select {
	case <-finished:
	case <-time.After(15 * time.Second):
		require.FailNow(t, "やり直しか終了で固まった")
	}
}

func TestCheckLoginPage(t *testing.T) {
	const redirect = "redirect_uri=http%3A%2F%2Flocalhost%3A1234%2Fcallback"
	tests := []struct {
		name, page    string
		local, remote bool
	}{
		{"正常系: claude.com", "https://claude.com/cai/oauth/authorize?" + redirect, true, true},
		{"正常系: Console", "https://platform.claude.com/oauth/authorize?" + redirect, true, true},
		{"正常系: コードを表示するページは、別のパソコンからだけ使う", "https://claude.ai/oauth/authorize?z-abc", false, true},
		{"異常系: 戻り先がこのパソコンではない", "https://claude.com/?redirect_uri=http%3A%2F%2Fevil.example%3A80%2F", false, true},
		{"異常系: 別のサイト", "https://claude.com.evil.example/?" + redirect, false, false},
		{"異常系: https以外", "javascript://claude.com/?" + redirect, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.local, checkLoginPage(tt.page, false) == nil)
			assert.Equal(t, tt.remote, checkLoginPage(tt.page, true) == nil)
		})
	}
}

func TestReadEvents_IgnoresSubagentsAndSeparatesTexts(t *testing.T) {
	const stream = `{"type":"system","subtype":"init","model":"claude-x","session_id":"s"}
not json
{"type":"assistant","parent_tool_use_id":"t0","message":{"content":[{"type":"tool_use","id":"sub","name":"Bash","input":{}}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"todo","name":"TodoWrite","input":{}}]}}
{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"text"}}}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"一"}}}
{"type":"stream_event","event":{"type":"content_block_start","content_block":{"type":"text"}}}
{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"二"}}}
{"type":"user","message":{"content":"文字列の本文"}}
{"type":"result","result":"一二"}
`
	var text strings.Builder
	parse := &parser{steps: map[string]session.DelegationStep{}, emit: func(e Event) {
		assert.Nil(t, e.Step)
		text.WriteString(e.Text)
	}}
	p := &process{lines: make(chan streamLine)}
	go p.read(t.Context(), strings.NewReader(stream), nil)
	for line := range p.lines {
		parse.handle(line)
	}
	assert.Equal(t, "一\n\n二", text.String())
}

func TestDescribe_MCPTools(t *testing.T) {
	for tool, want := range map[string]string{
		"mcp__claude-artifacts__list_files": "claude-artifacts を使う",
		"mcp__claude_ai_Google_Drive__read": "Google Drive を使う",
	} {
		label, code := describe(tool, []byte(`{}`))
		assert.Equal(t, want, label)
		assert.Equal(t, tool[strings.LastIndex(tool, "__")+2:], code)
	}
}

func TestDisplayModel(t *testing.T) {
	for id, want := range map[string]string{
		"claude-opus-5-6": "Opus 5.6", "claude-sonnet-5-20260101": "Sonnet 5", "claude-haiku-5-5-20260101": "Haiku 5.5",
		"claude-opus-5-6[1m]": "Opus 5.6", "custom": "custom",
	} {
		assert.Equal(t, want, DisplayModel(id), id)
	}
}
