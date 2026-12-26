package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// gatewayAddress は、VMから見た中継の宛先。このアプリの中だけにあり、ホストのポートは使わない。
	gatewayAddress = "mcp:80"
	// approvalServer と approvalTool は、操作の許可を求めるための、Claude Code向けのツール。
	approvalServer = "app"
	approvalTool   = "approve"
	connectTimeout = 30 * time.Second
	maxDetailRunes = 300
)

var (
	serverNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	envPattern        = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)
	anyObject         = json.RawMessage(`{"type":"object"}`)
)

// mcpServer は、普段のClaude Codeに設定されたMCPサーバー。
type mcpServer struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
}

// readMCPServers は、~/.claude.json から利用者全体のMCPサーバーを読み、環境変数を展開する。
func readMCPServers(file string) map[string]mcpServer {
	servers := decodeMCPServers(file)
	for name, s := range servers {
		s.URL, s.Command = expandEnv(s.URL), expandEnv(s.Command)
		for i := range s.Args {
			s.Args[i] = expandEnv(s.Args[i])
		}
		for key := range s.Headers {
			s.Headers[key] = expandEnv(s.Headers[key])
		}
		for key := range s.Env {
			s.Env[key] = expandEnv(s.Env[key])
		}
		servers[name] = s
	}
	return servers
}

func decodeMCPServers(file string) map[string]mcpServer {
	var config struct {
		Servers map[string]mcpServer `json:"mcpServers"`
	}
	if readJSON(file, &config) != nil {
		return nil
	}
	servers := map[string]mcpServer{}
	for name, s := range config.Servers {
		if !serverNamePattern.MatchString(name) || name == approvalServer || s.URL == "" && s.Command == "" {
			continue
		}
		servers[name] = s
	}
	return servers
}

// expandEnv は、Claude Codeと同じ ${NAME} と ${NAME:-既定値} を置き換える。
func expandEnv(s string) string {
	return envPattern.ReplaceAllStringFunc(s, func(match string) string {
		m := envPattern.FindStringSubmatch(match)
		if value, ok := os.LookupEnv(m[1]); ok {
			return value
		}
		return m[2]
	})
}

// gateway は、ホストで動くMCPサーバーをVMの中のClaude Codeに中継する。
//
// トークンや実行ファイルはホストに置いたままで、VMに渡るのはツールの一覧と結果だけになる。
type gateway struct {
	ctx     context.Context
	gate    *gate
	servers map[string]mcpServer
	mux     *http.ServeMux

	mu       sync.Mutex
	sessions []*mcp.ClientSession
}

func newGateway(ctx context.Context, g *gate, servers map[string]mcpServer) *gateway {
	w := &gateway{ctx: ctx, gate: g, servers: servers, mux: http.NewServeMux()}
	w.handle(approvalServer, func() (*mcp.Server, error) { return w.approval(), nil })
	for name, s := range servers {
		w.handle(name, func() (*mcp.Server, error) { return w.forward(name, s) })
	}
	return w
}

// handle は、最初に使われたときに open を呼ぶ。つながらなければ、次の接続でやり直す。
func (w *gateway) handle(name string, open func() (*mcp.Server, error)) {
	var mu sync.Mutex
	var server *mcp.Server
	w.mux.Handle("/"+name, mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		mu.Lock()
		defer mu.Unlock()
		if server == nil {
			var err error
			if server, err = open(); err != nil {
				slog.Warn("connect to mcp server", "name", name, "error", err)
				return nil
			}
		}
		return server
	}, nil))
}

func (w *gateway) ServeHTTP(rw http.ResponseWriter, r *http.Request) { w.mux.ServeHTTP(rw, r) }

// config は、VMの中のClaude Codeに渡すMCPの設定。
func (w *gateway) config() string {
	host := strings.TrimSuffix(gatewayAddress, ":80")
	servers := map[string]any{approvalServer: map[string]string{"type": "http", "url": "http://" + host + "/" + approvalServer}}
	for name := range w.servers {
		servers[name] = map[string]string{"type": "http", "url": "http://" + host + "/" + name}
	}
	data, _ := json.Marshal(map[string]any{"mcpServers": servers}) // 文字列だけなので失敗しない
	return string(data)
}

func (w *gateway) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range w.sessions {
		_ = s.Close()
	}
	w.sessions = nil
}

type headerTransport map[string]string

func (h headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for key, value := range h {
		r.Header.Set(key, value)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func (s mcpServer) transport(ctx context.Context) mcp.Transport {
	if s.URL != "" {
		return &mcp.StreamableClientTransport{Endpoint: s.URL, HTTPClient: &http.Client{Transport: headerTransport(s.Headers)}}
	}
	cmd := exec.CommandContext(ctx, s.Command, s.Args...)
	cmd.Env = os.Environ()
	for key, value := range s.Env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	return &mcp.CommandTransport{Command: cmd}
}

// forward は、ホスト側でMCPサーバーにつなぎ、同じツールを持つサーバーを作る。
func (w *gateway) forward(name string, s mcpServer) (*mcp.Server, error) {
	ctx, cancel := context.WithTimeout(w.ctx, connectTimeout)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "go-llama-chat", Version: "1"}, nil)
	upstream, err := client.Connect(ctx, s.transport(w.ctx), nil)
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	w.sessions = append(w.sessions, upstream)
	w.mu.Unlock()

	var instructions string
	if init := upstream.InitializeResult(); init != nil {
		instructions = init.Instructions
	}
	server := mcp.NewServer(&mcp.Implementation{Name: name, Version: "1"}, &mcp.ServerOptions{Instructions: instructions})
	for t, err := range upstream.Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("list tools: %w", err)
		}
		addTool(server, t, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return upstream.CallTool(ctx, &mcp.CallToolParams{Name: t.Name, Arguments: r.Params.Arguments})
		})
	}
	return server, nil
}

// addTool は、入力の定義が仕様に合わないツールを飛ばす。SDKは、合わないとpanicを起こす。
func addTool(server *mcp.Server, t *mcp.Tool, handler mcp.ToolHandler) {
	defer func() {
		if r := recover(); r != nil {
			slog.Warn("skip mcp tool", "name", t.Name, "error", r)
		}
	}()
	server.AddTool(t, handler)
}

// approval は、確認する設定のときに、Claude Codeが操作の許可を求める相手。
// https://code.claude.com/docs/en/cli-reference の --permission-prompt-tool
func (w *gateway) approval() *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: approvalServer, Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: approvalTool, Description: "操作の許可を利用者に求める", InputSchema: anyObject},
		func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var request struct {
				Tool  string          `json:"tool_name"`
				Input json.RawMessage `json:"input"`
			}
			if err := json.Unmarshal(r.Params.Arguments, &request); err != nil {
				return nil, errors.New("invalid approval request")
			}
			answer := map[string]any{"behavior": "allow", "updatedInput": request.Input}
			if !w.approve(ctx, request.Tool, request.Input) {
				answer = map[string]any{"behavior": "deny", "message": "利用者が許可しませんでした。別の方法で進めてください。"}
			}
			data, err := json.Marshal(answer)
			if err != nil {
				return nil, err
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}, nil
		})
	return server
}

// approve は、隔離した環境の外に働きかけるMCPのツールだけを利用者に尋ねる。
// コマンドの実行やファイルの操作はVMの中に閉じているため、尋ねない。
func (w *gateway) approve(ctx context.Context, tool string, input json.RawMessage) bool {
	server, name, ok := cutMCPTool(tool)
	if !ok {
		return true
	}
	group := mcpGroup(server)
	group.Detail = truncateRunes(name+" "+string(input), maxDetailRunes)
	return w.gate.allow(ctx, group)
}

// cutMCPTool は「mcp__サーバー__ツール」を分ける。
func cutMCPTool(tool string) (server, name string, ok bool) {
	rest, isMCP := strings.CutPrefix(tool, "mcp__")
	if !isMCP {
		return "", "", false
	}
	return strings.Cut(rest, "__")
}
