package claude

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	linux "github.com/goccy/go-linux"
	lnet "github.com/goccy/go-linux/net"
)

const (
	proxyAddress = "proxy:3128"
	dialTimeout  = 30 * time.Second
)

// claudeHosts は、Claude Codeの推論とログインに必要な接続先。確認せずに許可する。
// https://code.claude.com/docs/en/network-config
var claudeHosts = []string{"*.anthropic.com", "claude.ai", "*.claude.ai", "claude.com", "*.claude.com"}

// HostGroup は、まとめて許可を尋ねる接続先。
type HostGroup struct {
	ID    string   `json:"id"`
	Label string   `json:"label"`
	Hosts []string `json:"hosts"`
}

// hostGroups は、1つの道具が続けて使う接続先。1つずつ尋ねると、何度も手を止めることになる。
var hostGroups = []HostGroup{
	{"pypi", "Pythonパッケージの配布元", []string{"pypi.org", "files.pythonhosted.org"}},
	{"npm", "npmパッケージの配布元", []string{"registry.npmjs.org"}},
	{"go", "Goモジュールの配布元", []string{"proxy.golang.org", "sum.golang.org"}},
	{"debian", "Linuxの追加ソフトの配布元", []string{"deb.debian.org", "security.debian.org"}},
	{"github", "GitHub", []string{"github.com", "api.github.com", "codeload.github.com", "raw.githubusercontent.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com"}},
}

// GroupOf は接続先の属するまとまりを返す。まとまりがなければ、その接続先だけのものを作る。
func GroupOf(host string) HostGroup {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, g := range hostGroups {
		if slices.Contains(g.Hosts, host) {
			return g
		}
	}
	return HostGroup{ID: host, Label: host, Hosts: []string{host}}
}

// GroupByID は、設定に保存したIDからまとまりを復元する。
func GroupByID(id string) HostGroup {
	for _, g := range hostGroups {
		if g.ID == id {
			return g
		}
	}
	return HostGroup{ID: id, Label: id, Hosts: []string{id}}
}

type dialFunc func(ctx context.Context, network, address string) (net.Conn, error)

// gate はVMから外への接続を判断する。設定と尋ね方は、作業のたびに begin で受け取る。
type gate struct {
	ctx  context.Context
	dial dialFunc

	mu        sync.Mutex
	settings  Settings
	turn      context.Context // 作業していない間はnil
	ask       func(ctx context.Context, group HostGroup) bool
	decisions map[string]*decision
	hosts     []string
}

type decision struct {
	made chan struct{}
	ok   bool
}

func newGate(ctx context.Context, settings Settings) *gate {
	return &gate{ctx: ctx, dial: publicDialer.DialContext, settings: settings, decisions: map[string]*decision{}}
}

// begin は作業を始める。前の作業で許可した相手は引き継ぎ、断った相手はもう一度尋ねられるようにする。
func (g *gate) begin(ctx context.Context, settings Settings, ask func(context.Context, HostGroup) bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.settings, g.turn, g.ask, g.hosts = settings, ctx, ask, nil
	for id, d := range g.decisions {
		select {
		case <-d.made:
			if d.ok {
				continue
			}
		default:
		}
		delete(g.decisions, id)
	}
}

// end は作業を終え、作業中に接続した相手を返す。
func (g *gate) end() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.turn, g.ask = nil, nil
	return slices.Clone(g.hosts)
}

// permit は接続してよいかを返す。尋ねている間は、返事があるかctxが終わるまで待つ。
// 同じまとまりの接続先には、1回の作業で一度しか尋ねない。
func (g *gate) permit(ctx context.Context, host string) bool {
	host = strings.ToLower(host)
	if !g.allow(ctx, GroupOf(host)) {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !slices.Contains(g.hosts, host) {
		g.hosts = append(g.hosts, host)
	}
	return true
}

func (g *gate) allow(ctx context.Context, group HostGroup) bool {
	g.mu.Lock()
	if !g.settings.Mode.Asks() || slices.Contains(g.settings.AllowedHosts, group.ID) {
		g.mu.Unlock()
		return true
	}
	d, ok := g.decisions[group.ID]
	if !ok {
		if g.turn == nil || g.ask == nil {
			g.mu.Unlock()
			return false // 裏で動き続けているプログラムの接続は、尋ねる相手がいない
		}
		d = &decision{made: make(chan struct{})}
		g.decisions[group.ID] = d
		// 待ちきれずに接続をやめたプログラムが、許可の後にやり直せるよう、尋ね続ける。
		go func(ctx context.Context, ask func(context.Context, HostGroup) bool) {
			defer close(d.made)
			d.ok = ask(ctx, group)
		}(g.turn, g.ask)
	}
	g.mu.Unlock()

	select {
	case <-d.made:
		return d.ok
	case <-ctx.Done():
		return false
	}
}

// network はVMの接続の規則を作る。
//
// 多くの道具はプロキシを通る。プロキシなら、利用者の返事を長く待て、許可するまで名前の問い合わせも
// 外に出ない。プロキシを使わない接続も同じ規則で判断するが、名前の解決は10秒しか待てない。
func (g *gate) network(proxy *linux.Network) linux.NetworkConfig {
	config := linux.NetworkConfig{
		Join: proxy, Name: "workspace",
		Permit: func(ctx context.Context, to lnet.Destination) bool {
			// このパソコンやLANの中には、どの設定でも接続させない。
			if to.Addr.IsValid() && lnet.IsPrivate(to.Addr) {
				return false
			}
			if len(to.Names) > 0 {
				return g.permit(ctx, to.Names[0])
			}
			return g.permit(ctx, to.Addr.String())
		},
	}
	for _, host := range claudeHosts {
		config.Allow = append(config.Allow, lnet.Allow(host).Port(443))
	}
	return config
}

// proxyEnv は、VMの中の道具にプロキシを使わせる環境変数。
func proxyEnv() []string {
	proxy, direct := "http://"+proxyAddress, "localhost,127.0.0.1"
	for _, host := range claudeHosts {
		direct += "," + strings.TrimPrefix(host, "*")
	}
	return []string{
		"HTTP_PROXY=" + proxy, "HTTPS_PROXY=" + proxy, "http_proxy=" + proxy, "https_proxy=" + proxy,
		"NO_PROXY=" + direct, "no_proxy=" + direct,
		"PIP_DEFAULT_TIMEOUT=600", // 許可を待つ間に、pipがあきらめないようにする
	}
}

// ServeHTTP はVM専用のプロキシ。許可した相手にだけつなぐ。
func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := r.URL.Hostname()
	if host == "" || !g.permit(r.Context(), host) {
		http.Error(w, "接続は許可されませんでした。この接続なしで進めてください。", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodConnect {
		g.tunnel(w, r)
		return
	}
	r.RequestURI = ""
	r.Header.Del("Proxy-Connection")
	transport := &http.Transport{DialContext: g.dial, DisableKeepAlives: true}
	res, err := transport.RoundTrip(r)
	if err != nil {
		http.Error(w, "接続できませんでした", http.StatusBadGateway)
		return
	}
	defer func() { _ = res.Body.Close() }()
	for key, values := range res.Header {
		w.Header()[key] = values
	}
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}

func (g *gate) tunnel(w http.ResponseWriter, r *http.Request) {
	upstream, err := g.dial(r.Context(), "tcp", r.Host)
	if err != nil {
		http.Error(w, "接続できませんでした", http.StatusBadGateway)
		return
	}
	defer func() { _ = upstream.Close() }()
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		slog.Error("hijack proxy connection", "error", err)
		return
	}
	defer func() { _ = client.Close() }()
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		return
	}
	var copying sync.WaitGroup
	copying.Go(func() { forward(upstream, buffered) })
	copying.Go(func() { forward(client, upstream) })
	finished := make(chan struct{})
	go func() {
		copying.Wait()
		close(finished)
	}()
	select {
	case <-finished:
	case <-g.ctx.Done():
	}
}

// forward は片方向を最後まで流す。逆方向はまだ続いていることがあるため、書き込み側だけを閉じる。
func forward(dst net.Conn, src io.Reader) {
	_, _ = io.Copy(dst, src)
	if half, ok := dst.(interface{ CloseWrite() error }); ok {
		_ = half.CloseWrite()
		return
	}
	_ = dst.Close()
}

var errPrivateAddress = errors.New("connections to private addresses are not allowed")

// publicDialer は、許可した名前がこのパソコンやLANのアドレスに解決されても、つながない。
var publicDialer = &net.Dialer{
	Timeout: dialTimeout,
	Control: func(_, address string, _ syscall.RawConn) error {
		addr, err := netip.ParseAddrPort(address)
		if err != nil || lnet.IsPrivate(addr.Addr().Unmap()) {
			return errPrivateAddress
		}
		return nil
	},
}
