// Package claude は、手元のモデルの手に余る依頼をClaude Codeに任せる。
//
// Claude Codeは、github.com/goccy/go-linux がこのプロセスの中で動かすLinuxで実行する。
// ホストのうち見えるのは、会話ごとの作業場所とClaude Codeの設定の置き場所だけで、Vaultは渡さない。
package claude

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/storage"
)

var (
	// ErrNotReady は、環境の準備かログインが済んでいないことを表す。
	ErrNotReady = errors.New("claude is not ready")
	// ErrBusy は、同じ会話で別の作業が進んでいることを表す。
	ErrBusy = errors.New("another task is running in this session")
)

// Config は Client の置き場所。
type Config struct {
	// Data には、委任の設定と記録、作ったファイルのうち選んだものを置く。会話と同じ保存先にする。
	Data storage.Store
	// ConfigDir にはClaude Codeのログイン情報と会話を置く。Vaultは同期されることがあるため、Dataとは別の場所にする。
	ConfigDir string
	// DataDir には、会話をまたいで使うリポジトリの複製と、会話ごとの作業フォルダーを置く。
	DataDir string
	// CacheDir にはダウンロードしたClaude CodeとLinuxを置く。
	CacheDir string
	// HostClaude は、すでに入っていてVMの中でも動くClaude Code。空なら、専用のものをダウンロードする。
	HostClaude string
	// NativeClaude は、すでに入っていて、このパソコンで動くClaude Code。作業環境を起動せずにログインと
	// ログアウトをするために使う。空なら、専用のものをダウンロードする。
	NativeClaude string
	// UserDir は、利用者が普段使っているClaude Codeの設定の置き場所（~/.claude）。
	// 確認の仕方の初期値に使い、スキルなどを作業環境に写す。
	UserDir string
	// UserMCP は、普段のClaude CodeのMCPサーバーの設定ファイル（~/.claude.json）。
	UserMCP string
	// RepoStore は、GitHubから取得したリポジトリを保存しておく場所。ディスクが残らない環境で、
	// オブジェクトストレージをマウントしたフォルダーなどを指定する。空なら使わない。
	RepoStore string
	// Store は、ログイン情報と、SaveHome で保存した普段の設定を置く場所。RepoStoreと同じく、ディスクが
	// 残らない環境で使う。指定すると、UserDirとUserMCPの代わりに、保存した設定を使う。空なら使わない。
	Store string
	// RemoteLogin は、ブラウザが別のパソコンで動いていること。認証の後に表示されるコードを、
	// 画面に貼り付けてもらう。
	RemoteLogin bool
	// IdleTimeout は、最後の作業から作業環境を止めるまでの時間。0なら DefaultIdleTimeout。
	IdleTimeout time.Duration
	// Job は、終わるとディスクが消えるジョブの中で動くこと。会話の続きと作業の結果を次のジョブに引き継ぎ、
	// 時間のかかる確認はCIに任せるようにClaudeに伝える。
	Job bool
	// GitHubToken は、GitHubへの通信に付け足すトークンを返す。
	GitHubToken func(ctx context.Context) (string, error)
}

// DefaultConfig はOSの標準の置き場所を使う Config を返す。
func DefaultConfig() (Config, error) {
	config, err := os.UserConfigDir()
	if err != nil {
		return Config{}, fmt.Errorf("find config directory: %w", err)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return Config{}, fmt.Errorf("find cache directory: %w", err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Config{}, fmt.Errorf("find home directory: %w", err)
	}
	return Config{
		ConfigDir:    filepath.Join(config, "go-llama-chat", "claude"),
		DataDir:      filepath.Join(config, "go-llama-chat"),
		CacheDir:     filepath.Join(cache, "go-llama-chat"),
		HostClaude:   findHostClaude(),
		NativeClaude: findNativeClaude(),
		UserDir:      filepath.Join(home, ".claude"),
		UserMCP:      filepath.Join(home, ".claude.json"),
		GitHubToken:  hostGitHubToken,
	}, nil
}

// Client はClaude Codeの準備、ログイン、実行をまとめて扱う。
type Client struct {
	Settings   *SettingsStore
	Log        *Log
	Workspaces *Workspaces

	data      storage.Store
	env       *environment
	configDir string
	userDir   string
	dial      dialFunc
	github    *github
	mcpConfig string
	repoStore string
	githubURL string // テストで差し替える
	mirrors   sync.Mutex
	repos     *repositories

	remoteLogin bool
	idleTimeout time.Duration
	// 次の3つは、ジョブでなければnil
	transcripts *transcripts
	kept        *keptRepositories
	cache       *packageCache
	saved       savedState
	homeMu      sync.Mutex // 普段の設定を写す間、ほかの作業に触れさせない
	extensionMu sync.Mutex // 登録したものの、名前の確認から保存までを1つずつ行う
	stop        chan struct{}
	background  sync.WaitGroup

	mu      sync.Mutex
	login   *loginAttempt
	running map[string]bool // 作業中の会話
	lives   map[string]*live
	warm    *warmup
	closed  bool
}

// New はClientを作る。使い終わったら Close を呼ぶこと。
func New(cfg Config) (*Client, error) {
	if err := os.MkdirAll(cfg.ConfigDir, 0o700); err != nil {
		return nil, fmt.Errorf("create claude config directory: %w", err)
	}
	if cfg.GitHubToken == nil {
		cfg.GitHubToken = func(context.Context) (string, error) { return "", nil }
	}
	github, err := newGitHub(cfg.GitHubToken)
	if err != nil {
		return nil, fmt.Errorf("prepare github proxy: %w", err)
	}
	workspaces, err := newWorkspaces(cfg.Data)
	if err != nil {
		return nil, err
	}
	if cfg.Store != "" {
		home := filepath.Join(cfg.DataDir, "saved-home")
		cfg.UserDir, cfg.UserMCP = filepath.Join(home, ".claude"), filepath.Join(home, ".claude.json")
	}
	c := &Client{
		Settings:   newSettingsStore(cfg.Data, filepath.Join(cfg.UserDir, "settings.json")),
		Log:        newLog(cfg.Data),
		Workspaces: workspaces,
		data:       cfg.Data,
		env:        newEnvironment(cfg.CacheDir, cfg.HostClaude, cfg.NativeClaude, tools),
		configDir:  cfg.ConfigDir,
		userDir:    cfg.UserDir,
		dial:       publicDialer.DialContext,
		github:     github,
		mcpConfig:  cfg.UserMCP,
		repoStore:  cfg.RepoStore,
		githubURL:  "https://github.com/",
		repos:      newRepositories(filepath.Join(cfg.DataDir, "repositories")),
		running:    map[string]bool{},
		lives:      map[string]*live{},

		remoteLogin: cfg.RemoteLogin,
		idleTimeout: cmp.Or(cfg.IdleTimeout, DefaultIdleTimeout),
		saved:       savedState{dir: cfg.Store},
		stop:        make(chan struct{}),
	}
	if err := c.openSaved(); err != nil {
		return nil, errors.Join(err, c.env.close(), c.Workspaces.close())
	}
	if cfg.Job {
		c.handOver(cfg.Data)
	}
	c.repos.clean(time.Now())
	return c, nil
}

// PrepareEnvironment は、作業に必要なものをダウンロードし終えるまで待つ。
// コンテナイメージに含めておけば、起動した後のダウンロードが要らなくなる。
func PrepareEnvironment(ctx context.Context, cfg Config) error {
	e := newEnvironment(cfg.CacheDir, cfg.HostClaude, cfg.NativeClaude, tools)
	err := e.download(ctx)
	if err == nil {
		err = e.load()
	}
	return errors.Join(err, e.close())
}

// Close はログインを打ち切り、保存していない作業ファイルを消す。
func (c *Client) Close() error {
	c.cancelLogin()
	c.mu.Lock()
	if !c.closed {
		close(c.stop)
	}
	c.closed = true
	c.mu.Unlock()
	c.closeIdle()
	c.background.Wait()
	c.saveLogin()
	c.finishHandOver()
	return errors.Join(c.env.close(), c.Workspaces.close())
}

// Status は画面に見せる準備の状況。
type Status struct {
	Environment EnvironmentStatus `json:"environment"`
	Account     Account           `json:"account"`
	Settings    Settings          `json:"settings"`
}

// Ready は、すぐに作業を任せられるかを返す。
func (s Status) Ready() bool {
	return s.Environment.State == EnvironmentReady && s.Account.LoggedIn
}

// Status は準備の状況を返す。作業環境は起動しない。
func (c *Client) Status(context.Context) (Status, error) {
	settings, err := c.Settings.Get()
	if err != nil {
		return Status{}, err
	}
	s := Status{Environment: c.env.status(), Settings: settings}
	if s.Environment.State == EnvironmentReady {
		s.Account = c.Account()
	}
	return s, nil
}

// Prepare は環境のダウンロードを裏で始める。すでに準備済みなら、新しい版に更新する。
func (c *Client) Prepare() {
	c.env.prepare()
}
