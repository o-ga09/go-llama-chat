package claude

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sync"

	linux "github.com/goccy/go-linux"
)

const (
	guestClaudeDir = "/opt/claude"
	guestConfigDir = "/claude-config"
	guestWorkDir   = "/work"
	memoryBytes    = 2 << 30
)

// machine は、Claude Codeを動かすLinux。
type machine struct {
	*linux.Machine
	claude  string // VMの中でのClaude Codeのパス
	closers []io.Closer
	once    sync.Once
	err     error
}

// startMachine はVMを起動する。workDir が空なら作業場所を渡さない。
//
// パソコンの負荷が高いと、VMのネットワークの準備が間に合わずに失敗することがあるため、一度だけやり直す。
func (c *Client) startMachine(g *gate, workDir string, programs ...linux.Program) (*machine, error) {
	m, err := c.boot(g, workDir, programs)
	if err == nil || errors.Is(err, ErrNotReady) {
		return m, err
	}
	slog.Warn("start linux again", "error", err)
	return c.boot(g, workDir, programs)
}

func (c *Client) boot(g *gate, workDir string, programs []linux.Program) (_ *machine, err error) {
	image, claudePath, err := c.env.files()
	if err != nil {
		return nil, err
	}
	m := &machine{claude: path.Join(guestClaudeDir, filepath.Base(claudePath))}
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
	if workDir != "" {
		workMount, err := mount(guestWorkDir, workDir, false)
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

	cpu := linux.CPUConfig{Count: min(4, runtime.NumCPU())}
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		cpu.JIT = linux.BasicBlockJIT // なければ、CPUを使う処理が10倍ほど遅くなる
	}
	m.Machine, err = linux.New(linux.Config{
		Image:    image,
		Mounts:   mounts,
		Programs: programs,
		Network:  g.network(network),
		Limits:   linux.Limits{MemoryBytes: memoryBytes},
		CPU:      cpu,
		Process: linux.ProcessConfig{
			User: "root", WorkDir: workingDir,
			Env: append([]string{
				"HOME=/root",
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
			}, proxyEnv()...),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("start linux: %w", err)
	}
	return m, nil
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
