package claude

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"

	linux "github.com/goccy/go-linux"
)

const (
	guestClaudeDir = "/opt/claude"
	guestConfigDir = "/claude-config"
	guestWorkDir   = "/work"
	guestCacheDir  = "/cache"
	memoryBytes    = 4 << 30 // 使った分だけ確保される
)

// machine は、Claude Codeを動かすLinux。
type machine struct {
	*linux.Machine
	claude  string // VMの中でのClaude Codeのパス
	repo    *shared
	closers []io.Closer
	once    sync.Once
	err     error
}

// guest は、VMに見せるもの。
type guest struct {
	// workDir が空なら、作業場所も道具も渡さない。
	workDir  string
	repo     *shared
	programs []linux.Program
}

// startMachine はVMを起動する。
//
// パソコンの負荷が高いと、VMのネットワークの準備が間に合わずに失敗することがあるため、一度だけやり直す。
func (c *Client) startMachine(g *gate, guest guest) (*machine, error) {
	c.loadLogin()
	m, err := c.boot(g, guest)
	if err == nil || errors.Is(err, ErrNotReady) {
		return m, err
	}
	slog.Warn("start linux again", "error", err)
	return c.boot(g, guest)
}

func (c *Client) boot(g *gate, guest guest) (_ *machine, err error) {
	image, claudePath, err := c.env.files()
	if err != nil {
		return nil, err
	}
	m := &machine{repo: guest.repo, claude: path.Join(guestClaudeDir, filepath.Base(claudePath))}
	defer func() {
		if err != nil {
			err = errors.Join(err, m.Close())
		}
	}()
	mount := func(guest, host string, readOnly bool) (linux.Mount, error) {
		dir, err := linux.OpenHostDir(host)
		if err != nil {
			return linux.Mount{}, fmt.Errorf("open %s: %w", host, err)
		}
		m.closers = append(m.closers, dir)
		return linux.Mount{Path: guest, FS: dir, ReadOnly: readOnly}, nil
	}
	claudeMount, err := mount(guestClaudeDir, filepath.Dir(claudePath), true)
	if err != nil {
		return nil, err
	}
	configMount, err := mount(guestConfigDir, c.configDir, false)
	if err != nil {
		return nil, err
	}
	mounts := []linux.Mount{claudeMount, configMount}
	workingDir := "/"
	if guest.repo != nil {
		repoMount, err := mount(guestRepoDir, guest.repo.sharedDir(), false)
		if err != nil {
			return nil, err
		}
		inboxMount, err := mount(guestInboxDir, guest.repo.inboxDir(), true)
		if err != nil {
			return nil, err
		}
		mounts = append(mounts, repoMount, inboxMount)
	}
	if guest.workDir != "" {
		toolsMount, err := mount(guestToolsDir, c.env.toolsDir(), true)
		if err != nil {
			return nil, err
		}
		// 依存パッケージのキャッシュ。会話をまたいで使い、同じものを何度もダウンロードしないようにする。
		cacheDir := filepath.Join(c.env.dir, "guest-cache")
		if err := os.MkdirAll(cacheDir, 0o700); err != nil {
			return nil, err
		}
		cacheMount, err := mount(guestCacheDir, cacheDir, false)
		if err != nil {
			return nil, err
		}
		mounts = append(mounts, toolsMount, cacheMount)
		workMount, err := mount(guestWorkDir, guest.workDir, false)
		if err != nil {
			return nil, err
		}
		mounts, workingDir = append(mounts, workMount), guestWorkDir
	}

	network := &linux.Network{}
	listener, err := network.Listen("tcp", proxyAddress)
	if err != nil {
		return nil, fmt.Errorf("start proxy: %w", err)
	}
	proxy := &http.Server{Handler: g, ReadHeaderTimeout: dialTimeout}
	go func() {
		if err := proxy.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("proxy stopped", "error", err)
		}
	}()
	m.closers = append(m.closers, proxy)

	if g.gateway != nil {
		listener, err := network.Listen("tcp", gatewayAddress)
		if err != nil {
			return nil, fmt.Errorf("start mcp gateway: %w", err)
		}
		server := &http.Server{Handler: g.gateway, ReadHeaderTimeout: dialTimeout}
		go func() { _ = server.Serve(listener) }()
		m.closers = append(m.closers, server)
	}

	cpu := linux.CPUConfig{Count: min(4, runtime.NumCPU())}
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		cpu.JIT = linux.BasicBlockJIT // なければ、CPUを使う処理が10倍ほど遅くなる
	}
	m.Machine, err = linux.New(linux.Config{
		Image:    image,
		Mounts:   mounts,
		Programs: guest.programs,
		Network:  g.network(network),
		Limits:   linux.Limits{MemoryBytes: memoryBytes},
		CPU:      cpu,
		Process: linux.ProcessConfig{
			User: "root", WorkDir: workingDir,
			Env: append([]string{
				"HOME=/root",
				"GOBIN=/usr/local/bin",
				"GOMODCACHE=" + guestCacheDir + "/go-mod",
				"GOCACHE=" + guestCacheDir + "/go-build",
				"GOFLAGS=-modcacherw",
				"NPM_CONFIG_PREFIX=/usr/local",
				"NPM_CONFIG_CACHE=" + guestCacheDir + "/npm",
				"NPM_CONFIG_STORE_DIR=" + guestCacheDir + "/pnpm",
				"PIP_CACHE_DIR=" + guestCacheDir + "/pip",
				"MCP_TOOL_TIMEOUT=86400000", // 許可を待つ間に、あきらめないようにする
				"NODE_EXTRA_CA_CERTS=" + guestCAFile,
				"PIP_BREAK_SYSTEM_PACKAGES=1", // 使い捨ての環境なので、Debianの管理と分けなくてよい
				"PIP_ROOT_USER_ACTION=ignore",
				"PIP_DISABLE_PIP_VERSION_CHECK=1",
				"CLAUDE_CONFIG_DIR=" + guestConfigDir,
				"IS_SANDBOX=1", // 隔離された環境だと伝え、rootでの実行を認めさせる
				// 更新や統計の送信で、利用者に接続の許可を尋ねないようにする。
				// まとめて止める CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC は、アーティファクトも止めてしまう。
				"DISABLE_AUTOUPDATER=1",
				"DISABLE_TELEMETRY=1",
				"DISABLE_ERROR_REPORTING=1",
				"CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL=1",
				// claude.aiのアーティファクト（デザインなど）は、-p では既定で使えない。
				// 公式の資料にない指定なので、効かなくなったらClaude Codeの更新を疑うこと。
				"CLAUDE_CODE_ARTIFACT=1",
				"CLAUDE_CODE_ARTIFACT_AUTO_OPEN=0", // VMの中にはブラウザがない
			}, slices.Concat(proxyEnv(), c.githubEnv(g.ctx))...),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("start linux: %w", err)
	}
	if guest.workDir != "" {
		res, err := m.Exec(g.ctx, "sh", "-c", setupScript(c.env.tools)+c.gitScript(g.ctx))
		if err != nil || res.ExitCode != 0 {
			return nil, errors.Join(fmt.Errorf("set up linux: exit code %d: %s", res.ExitCode, res.Stderr), err)
		}
	}
	return m, nil
}

// githubEnv は、ホストでGitHubにログインしていれば、ghにもログイン済みだと思わせる。
// 本物のトークンは、VMを出た後にプロキシが付け足す。
func (c *Client) githubEnv(ctx context.Context) []string {
	if c.github.credential(ctx) == "" {
		return nil
	}
	return []string{"GH_TOKEN=provided-by-go-llama-chat"}
}

// gitScript は、プロキシの証明書を信頼させ、gitの作者と接続方法を設定する。
func (c *Client) gitScript(ctx context.Context) string {
	name, email := hostGitConfig(ctx)
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	config := "[safe]\n\tdirectory = *\n[init]\n\tdefaultBranch = main\n" +
		"[url \"https://github.com/\"]\n\tinsteadOf = git@github.com:\n\tinsteadOf = ssh://git@github.com/\n"
	if name != "" && email != "" {
		config += "[user]\n\tname = " + strconv.Quote(name) + "\n\temail = " + strconv.Quote(email) + "\n"
	}
	return "mkdir -p /etc/ssl/certs\nprintf %s " + quote(c.github.certificate()) + " > " + guestCAFile +
		"\ncat " + guestCAFile + " >> /etc/ssl/certs/ca-certificates.crt\nprintf %s " + quote(config) + " > /etc/gitconfig\n"
}

// Close はVMを止め、その後で渡していたフォルダーを閉じる。何度呼んでもよい。
func (m *machine) Close() error {
	m.once.Do(func() {
		var errs []error
		if m.Machine != nil {
			errs = append(errs, m.Machine.Close())
		}
		for _, closer := range slices.Backward(m.closers) {
			errs = append(errs, closer.Close())
		}
		m.err = errors.Join(errs...)
	})
	return m.err
}

// claudeOnlyGate は、Claude Code自身の通信だけを許す。ログインの操作に使う。
func claudeOnlyGate(ctx context.Context) *gate {
	return newGate(ctx, Settings{Mode: ModeManual})
}
