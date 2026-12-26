package claude

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	guestCAFile    = "/etc/ssl/go-llama-chat.pem"
	maxGraphQLBody = 1 << 20
	tokenLifetime  = 10 * time.Minute
)

// githubHosts は、認証を付け足す接続先。
var githubHosts = []string{"github.com", "api.github.com", "uploads.github.com"}

// gitPath は、gitがリポジトリの読み書きに使うパス。
var gitPath = regexp.MustCompile(`^/[^/]+/[^/]+?(\.git)?/(info/refs|git-upload-pack|git-receive-pack|info/lfs/.*)$`)

// github は、VMからGitHubへの通信に、ホストのログインを付け足す。
//
// トークンをVMに渡すと、中のプログラムが持ち出せてしまう。代わりに、VMだけが信頼する証明書で
// 通信をいったん受け取り、認証を付けてからGitHubに送る。
type github struct {
	token func(ctx context.Context) (string, error)
	ca    *x509.Certificate
	key   *ecdsa.PrivateKey

	mu      sync.Mutex
	leaves  map[string]*tls.Certificate
	cached  string
	expires time.Time
}

func newGitHub(token func(ctx context.Context) (string, error)) (*github, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "go-llama-chat"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	ca, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &github{token: token, ca: ca, key: key, leaves: map[string]*tls.Certificate{}}, nil
}

// hostGitHubToken は、ホストのghのログインを使う。ghがなければ、環境変数を見る。
func hostGitHubToken(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "gh", "auth", "token", "--hostname", "github.com").Output(); err == nil {
		return strings.TrimSpace(string(out)), nil
	}
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if token := strings.TrimSpace(os.Getenv(name)); token != "" {
			return token, nil
		}
	}
	return "", errors.New("not logged in to GitHub")
}

// credential はトークンを返す。ログインしていなければ空を返す。
func (h *github) credential(ctx context.Context) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if time.Now().Before(h.expires) {
		return h.cached
	}
	token, err := h.token(ctx)
	if err != nil {
		token = ""
	}
	h.cached, h.expires = token, time.Now().Add(tokenLifetime)
	return token
}

// certificate は、VMに信頼させる証明書をPEMで返す。
func (h *github) certificate() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: h.ca.Raw}))
}

func (h *github) leaf(host string) (*tls.Certificate, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if leaf, ok := h.leaves[host]; ok {
		return leaf, nil
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: h.ca.NotBefore, NotAfter: h.ca.NotAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, h.ca, &h.key.PublicKey, h.key)
	if err != nil {
		return nil, err
	}
	leaf := &tls.Certificate{Certificate: [][]byte{der, h.ca.Raw}, PrivateKey: h.key}
	h.leaves[host] = leaf
	return leaf, nil
}

func (h *github) intercepts(ctx context.Context, address string) bool {
	host, port, err := net.SplitHostPort(address)
	return h != nil && err == nil && port == "443" && slices.Contains(githubHosts, host) && h.credential(ctx) != ""
}

// serve は、CONNECTで開いた接続の中のHTTPSを受け取り、認証を付けて転送する。
func (h *github) serve(g *gate, conn net.Conn, address string) {
	host, _, _ := net.SplitHostPort(address)
	leaf, err := h.leaf(host)
	if err != nil {
		slog.Error("issue certificate", "error", err)
		return
	}
	secure := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{*leaf}, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"}})
	transport := &http.Transport{DialContext: g.dial, TLSClientConfig: g.tls, ForceAttemptHTTP2: true}
	defer transport.CloseIdleConnections()
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host, r.Out.Host = "https", host, host
			h.authorize(r.Out, host)
		},
		FlushInterval: -1,
		ErrorLog:      slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn),
	}
	done := make(chan struct{})
	server := &http.Server{
		ReadHeaderTimeout: dialTimeout,
		ErrorLog:          slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isGitHubWrite(host, r) && !g.allow(r.Context(), githubWriteGroup(r)) {
				http.Error(w, `{"message":"利用者が、GitHubへの書き込みを許可しませんでした。"}`, http.StatusForbidden)
				return
			}
			proxy.ServeHTTP(w, r)
		}),
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateClosed || state == http.StateHijacked {
				close(done)
			}
		},
	}
	listener := &singleListener{conn: secure, done: done}
	go func() { _ = server.Serve(listener) }()
	select {
	case <-done:
	case <-g.ctx.Done():
	}
	_ = server.Close()
}

func (h *github) authorize(r *http.Request, host string) {
	token := h.credential(r.Context())
	switch {
	case host != "github.com":
		r.Header.Set("Authorization", "Bearer "+token)
	case gitPath.MatchString(r.URL.Path):
		r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token)))
	}
}

// isGitHubWrite は、リポジトリやIssueなどを変える通信かを返す。
func isGitHubWrite(host string, r *http.Request) bool {
	if host == "github.com" {
		return strings.HasSuffix(r.URL.Path, "/git-receive-pack")
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return false
	}
	if r.URL.Path != "/graphql" {
		return true
	}
	// GraphQLは、読むだけでもPOSTになる。
	body, err := io.ReadAll(io.LimitReader(r.Body, maxGraphQLBody))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(body), r.Body), r.Body}
	var request struct {
		Query string `json:"query"`
	}
	if err != nil || json.Unmarshal(body, &request) != nil {
		return true
	}
	return strings.Contains(request.Query, "mutation")
}

// singleListener は、1つの接続だけを渡すListener。
type singleListener struct {
	conn net.Conn
	once sync.Once
	done <-chan struct{}
}

func (l *singleListener) Accept() (net.Conn, error) {
	var conn net.Conn
	l.once.Do(func() { conn = l.conn })
	if conn != nil {
		return conn, nil
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *singleListener) Close() error   { return nil }
func (l *singleListener) Addr() net.Addr { return l.conn.LocalAddr() }

// hostGitConfig は、コミットの作者をホストのgitの設定から読む。
func hostGitConfig(ctx context.Context) (name, email string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	read := func(key string) string {
		out, _ := exec.CommandContext(ctx, "git", "config", "--global", "--get", key).Output()
		return strings.TrimSpace(string(out))
	}
	return read("user.name"), read("user.email")
}
