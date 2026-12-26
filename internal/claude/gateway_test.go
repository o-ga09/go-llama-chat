package claude

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// echoServer は、受け取った引数と環境変数を返すMCPサーバー。
func echoServer() *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "echo", Version: "1"}, &mcp.ServerOptions{Instructions: "使い方"})
	server.AddTool(&mcp.Tool{Name: "echo", InputSchema: anyObject}, func(_ context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(r.Params.Arguments) + os.Getenv("ECHO_SECRET")}}}, nil
	})
	return server
}

// テストの実行ファイル自身を、標準入出力で話すMCPサーバーとしても使う。
func TestMain(m *testing.M) {
	if os.Getenv("ECHO_SERVER") != "" {
		_ = echoServer().Run(context.Background(), &mcp.StdioTransport{})
		return
	}
	os.Exit(m.Run())
}

func TestReadMCPServers(t *testing.T) {
	t.Setenv("HOST_TOKEN", "abc")
	file := filepath.Join(t.TempDir(), ".claude.json")
	require.NoError(t, os.WriteFile(file, []byte(`{"oauthAccount":{},"mcpServers":{
		"web":{"type":"http","url":"https://${MISSING:-example.com}/mcp","headers":{"Authorization":"Bearer ${HOST_TOKEN}"}},
		"local":{"command":"npx","args":["-y","${HOST_TOKEN}"],"env":{"A":"${HOST_TOKEN}"}},
		"app":{"command":"x"},"bad name":{"command":"x"},"empty":{}}}`), 0o600))

	assert.Equal(t, map[string]mcpServer{
		"web":   {URL: "https://example.com/mcp", Headers: map[string]string{"Authorization": "Bearer abc"}},
		"local": {Command: "npx", Args: []string{"-y", "abc"}, Env: map[string]string{"A": "abc"}},
	}, readMCPServers(file))
	assert.Empty(t, readMCPServers(filepath.Join(t.TempDir(), "none")))
}

func connect(t *testing.T, endpoint string) *mcp.ClientSession {
	t.Helper()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: endpoint, MaxRetries: -1}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func callText(t *testing.T, client *mcp.ClientSession, tool string, args any) string {
	t.Helper()
	res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	require.NoError(t, err)
	require.Len(t, res.Content, 1)
	return res.Content[0].(*mcp.TextContent).Text
}

func TestGateway_ForwardsHostServers(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return echoServer() }, &mcp.StreamableHTTPOptions{Stateless: true}).ServeHTTP(w, r)
	}))
	t.Cleanup(remote.Close)
	exe, err := os.Executable()
	require.NoError(t, err)
	w := newGateway(t.Context(), newGate(t.Context(), Settings{}), map[string]mcpServer{
		"stdio":  {Command: exe, Env: map[string]string{"ECHO_SERVER": "1", "ECHO_SECRET": "!"}},
		"http":   {URL: remote.URL, Headers: map[string]string{"Authorization": "Bearer secret"}},
		"denied": {URL: remote.URL},
	})
	t.Cleanup(w.close)
	srv := httptest.NewServer(w)
	t.Cleanup(srv.Close)

	stdio := connect(t, srv.URL+"/stdio")
	assert.Equal(t, "使い方", stdio.InitializeResult().Instructions)
	assert.Equal(t, `{"a":1}!`, callText(t, stdio, "echo", map[string]int{"a": 1}))
	assert.Equal(t, `{"a":2}`, callText(t, connect(t, srv.URL+"/http"), "echo", map[string]int{"a": 2}))
	_, err = mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: srv.URL + "/denied", MaxRetries: -1}, nil)
	require.Error(t, err)

	config := w.config()
	assert.Equal(t, config, w.config(), "同じ設定なら同じ文字列になり、プロセスを使い回せること")
	assert.NotContains(t, config, "secret", "トークンをVMに渡さないこと")
	assert.JSONEq(t, `{"mcpServers":{"app":{"type":"http","url":"http://mcp/app"},"denied":{"type":"http","url":"http://mcp/denied"},
		"http":{"type":"http","url":"http://mcp/http"},"stdio":{"type":"http","url":"http://mcp/stdio"}}}`, config)
}

func TestGateway_Approval(t *testing.T) {
	g := newGate(t.Context(), Settings{Mode: ModeManual})
	var asked []HostGroup
	allow := true
	g.begin(t.Context(), Settings{Mode: ModeManual, AllowedHosts: []string{"mcp:trusted"}}, func(_ context.Context, group HostGroup) bool {
		asked = append(asked, group)
		return allow
	})
	srv := httptest.NewServer(newGateway(t.Context(), g, nil))
	t.Cleanup(srv.Close)
	client := connect(t, srv.URL+"/app")
	behavior := func(tool string) string {
		var answer struct {
			Behavior     string          `json:"behavior"`
			UpdatedInput json.RawMessage `json:"updatedInput"`
		}
		text := callText(t, client, "approve", map[string]any{"tool_name": tool, "input": map[string]string{"x": "y"}, "tool_use_id": "1"})
		require.NoError(t, json.Unmarshal([]byte(text), &answer))
		if answer.Behavior == "allow" {
			assert.JSONEq(t, `{"x":"y"}`, string(answer.UpdatedInput))
		}
		return answer.Behavior
	}

	assert.Equal(t, "allow", behavior("Bash"), "VMの中の操作は尋ねないこと")
	assert.Equal(t, "allow", behavior("mcp__trusted__delete"))
	assert.Empty(t, asked)
	assert.Equal(t, "allow", behavior("mcp__claude_ai_Gmail__send_message"))
	assert.Equal(t, "allow", behavior("mcp__claude_ai_Gmail__search"))
	allow = false
	assert.Equal(t, "deny", behavior("mcp__github__create_issue"))
	assert.Equal(t, []HostGroup{
		{ID: "mcp:claude_ai_Gmail", Kind: AccessMCP, Label: "Gmail", Hosts: []string{}, Detail: `send_message {"x":"y"}`},
		{ID: "mcp:github", Kind: AccessMCP, Label: "github", Hosts: []string{}, Detail: `create_issue {"x":"y"}`},
	}, asked, "サーバーごとに一度だけ尋ねること")
}

func TestGitHubProxy(t *testing.T) {
	type seen struct{ method, host, path, auth, body string }
	var last seen
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		last = seen{r.Method, r.Host, r.URL.Path, r.Header.Get("Authorization"), string(body)}
	}))
	t.Cleanup(upstream.Close)
	h, err := newGitHub(func(context.Context) (string, error) { return "host-token", nil })
	require.NoError(t, err)
	g := newGate(t.Context(), Settings{})
	g.github = h
	g.tls = &tls.Config{InsecureSkipVerify: true} // テスト用のサーバーの証明書は、GitHubのものではない
	g.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
	}
	var asked []string
	g.begin(t.Context(), Settings{Mode: ModeManual, AllowedHosts: []string{"github"}}, func(_ context.Context, group HostGroup) bool {
		asked = append(asked, group.ID+" "+group.Detail)
		return false
	})
	proxy := httptest.NewServer(g)
	t.Cleanup(proxy.Close)
	proxyURL, err := url.Parse(proxy.URL)
	require.NoError(t, err)
	pool := x509.NewCertPool()
	require.True(t, pool.AppendCertsFromPEM([]byte(h.certificate())))
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL), TLSClientConfig: &tls.Config{RootCAs: pool}}}
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:host-token"))

	tests := []struct {
		name, method, url, body string
		auth                    string
		denied                  bool
	}{
		{"正常系: APIにログインを付け足す", "GET", "https://api.github.com/user", "", "Bearer host-token", false},
		{"正常系: gitの読み込み", "GET", "https://github.com/o/r.git/info/refs", "", basic, false},
		{"正常系: 普通のページには付けない", "GET", "https://github.com/o/r/releases", "", "token guest", false},
		{"正常系: GraphQLの読み込みは尋ねない", "POST", "https://api.github.com/graphql", `{"query":"query { viewer { login } }"}`, "Bearer host-token", false},
		{"異常系: GraphQLの書き込みは尋ねる", "POST", "https://api.github.com/graphql", `{"query":"mutation { x }"}`, "", true},
		{"異常系: APIの書き込みは尋ねる", "POST", "https://api.github.com/repos/o/r/issues", `{}`, "", true},
		{"異常系: gitの書き込みは尋ねる", "POST", "https://github.com/o/r.git/git-receive-pack", "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g.begin(t.Context(), g.settings, g.ask) // 断った後も、次の作業では尋ね直す
			asked, last = nil, seen{}
			req, err := http.NewRequestWithContext(t.Context(), tt.method, tt.url, strings.NewReader(tt.body))
			require.NoError(t, err)
			req.Header.Set("Authorization", "token guest")
			res, err := client.Do(req)
			require.NoError(t, err)
			require.NoError(t, res.Body.Close())
			if tt.denied {
				assert.Equal(t, http.StatusForbidden, res.StatusCode)
				assert.Equal(t, []string{"github-write " + tt.method + " " + req.URL.Path}, asked)
				assert.Empty(t, last, "GitHubに届かないこと")
				return
			}
			assert.Equal(t, http.StatusOK, res.StatusCode)
			assert.Empty(t, asked)
			assert.Equal(t, seen{tt.method, req.URL.Host, req.URL.Path, tt.auth, tt.body}, last)
		})
	}
}
