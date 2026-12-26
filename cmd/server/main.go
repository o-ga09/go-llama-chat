// Command server はWeb UIとAPIを配信するサーバーを起動する。
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/chat"
	"github.com/o-ga09/go-llama-chat/internal/claude"
	"github.com/o-ga09/go-llama-chat/internal/cloudrun"
	"github.com/o-ga09/go-llama-chat/internal/config"
	"github.com/o-ga09/go-llama-chat/internal/llm"
	"github.com/o-ga09/go-llama-chat/internal/profile"
	"github.com/o-ga09/go-llama-chat/internal/server"
	"github.com/o-ga09/go-llama-chat/internal/session"
	"github.com/o-ga09/go-llama-chat/internal/storage"
	"github.com/o-ga09/go-llama-chat/web"
)

const (
	addrEnv           = "GO_LLAMA_CHAT_ADDR"
	vaultEnv          = "GO_LLAMA_CHAT_VAULT"
	bucketEnv         = "GO_LLAMA_CHAT_BUCKET"
	googleClientIDEnv = "GO_LLAMA_CHAT_GOOGLE_CLIENT_ID"
	repoStoreEnv      = "GO_LLAMA_CHAT_REPO_STORE"
	claudeStoreEnv    = "GO_LLAMA_CHAT_CLAUDE_STORE"
	remoteLoginEnv    = "GO_LLAMA_CHAT_REMOTE_LOGIN"
	jobEnv            = "GO_LLAMA_CHAT_JOB"
	idleTimeoutEnv    = "GO_LLAMA_CHAT_IDLE_TIMEOUT"
	shutdownTimeout   = 5 * time.Second
)

func main() {
	addr := flag.String("addr", cmp.Or(os.Getenv(addrEnv), "127.0.0.1:8080"), "listen address (env: "+addrEnv+")")
	vault := flag.String("vault", os.Getenv(vaultEnv), "vault directory for chat history (env: "+vaultEnv+")")
	bucket := flag.String("bucket", os.Getenv(bucketEnv),
		"Cloud Storage location (gs://bucket/folder) that keeps everything instead of -vault (env: "+bucketEnv+")")
	googleClientID := flag.String("google-client-id", os.Getenv(googleClientIDEnv),
		"OAuth client ID for importing the name and icon from a Google account (env: "+googleClientIDEnv+")")
	repoStore := flag.String("repo-store", os.Getenv(repoStoreEnv),
		"directory (e.g. a mounted bucket) that keeps GitHub repositories across restarts (env: "+repoStoreEnv+")")
	claudeStore := flag.String("claude-store", os.Getenv(claudeStoreEnv),
		"directory (e.g. a mounted bucket) that keeps the Claude login and the settings saved by -save-claude-settings (env: "+claudeStoreEnv+")")
	remoteLoginDefault, err := strconv.ParseBool(cmp.Or(os.Getenv(remoteLoginEnv), "false"))
	if err != nil {
		slog.Error("invalid "+remoteLoginEnv, "error", err)
		os.Exit(2)
	}
	remoteLogin := flag.Bool("remote-login", remoteLoginDefault,
		"log in to Claude by pasting a code, for when the browser runs on another computer (env: "+remoteLoginEnv+")")
	job := flag.String("job", os.Getenv(jobEnv),
		"Cloud Run job (projects/PROJECT/locations/REGION/jobs/NAME) that runs Claude instead of this process; needs -bucket (env: "+jobEnv+")")
	idleTimeoutDefault, err := time.ParseDuration(cmp.Or(os.Getenv(idleTimeoutEnv), claude.DefaultIdleTimeout.String()))
	if err != nil {
		slog.Error("invalid "+idleTimeoutEnv, "error", err)
		os.Exit(2)
	}
	idleTimeout := flag.Duration("idle-timeout", idleTimeoutDefault,
		"how long to keep Claude's environment after its last reply (env: "+idleTimeoutEnv+")")
	jobWorker := flag.Bool("job-worker", false, "work as the job started by a server with -job, then exit")
	prepareClaude := flag.Bool("prepare-claude", false,
		"download what delegating to Claude needs, then exit (for building container images)")
	saveSettings := flag.Bool("save-claude-settings", false,
		"save your Claude Code settings (~/.claude) to -claude-store, then exit")
	llmConfig := config.BindLLM(flag.CommandLine)
	flag.Parse()
	if *prepareClaude {
		if err := prepare(); err != nil {
			slog.Error("prepare claude", "error", err)
			os.Exit(1)
		}
		return
	}
	if *saveSettings {
		if err := saveClaudeSettings(*claudeStore); err != nil {
			slog.Error("save claude settings", "error", err)
			os.Exit(1)
		}
		return
	}

	claudeConfig, err := claude.DefaultConfig()
	if err == nil {
		claudeConfig.RepoStore, claudeConfig.Store, claudeConfig.RemoteLogin = *repoStore, *claudeStore, *remoteLogin
		claudeConfig.IdleTimeout = *idleTimeout
		if *jobWorker {
			err = runJob(*bucket, claudeConfig)
		} else {
			err = run(*addr, *vault, *bucket, *googleClientID, *job, claudeConfig, llmConfig)
		}
	}
	if err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func prepare() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := claude.DefaultConfig()
	if err != nil {
		return err
	}
	slog.Info("downloading", "to", cfg.CacheDir, "installed_claude", cfg.HostClaude)
	return claude.PrepareEnvironment(ctx, cfg)
}

func saveClaudeSettings(store string) error {
	if store == "" {
		return fmt.Errorf("where to save is required: set -claude-store or %s", claudeStoreEnv)
	}
	cfg, err := claude.DefaultConfig()
	if err != nil {
		return err
	}
	cfg.Store = store
	return claude.SaveHome(cfg)
}

// runJob は、-job を指定したサーバーから頼まれた作業を進める。
func runJob(bucket string, claudeConfig claude.Config) (err error) {
	if bucket == "" {
		return fmt.Errorf("-job-worker needs -bucket (%s)", bucketEnv)
	}
	handler, data, closeData, err := openData("", bucket)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeData()) }()
	claudeConfig.Data, claudeConfig.Job = data, true
	delegate, err := claude.New(claudeConfig)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, delegate.Close()) }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	runner := newRunner(handler, delegate)
	runner.StoreFiles = true
	job := chat.Job{Runner: runner, Data: data, Idle: claudeConfig.IdleTimeout, Timing: chat.DefaultTiming()}
	return job.Run(ctx)
}

func newRunner(handler server.Config, delegate *claude.Client) chat.Runner {
	return chat.Runner{
		Sessions: handler.Sessions, Attachments: handler.Attachments,
		Delegate: delegate, Log: delegate.Log, Workspaces: delegate.Workspaces,
	}
}

func run(addr, vault, bucket, googleClientID, job string, claudeConfig claude.Config, llmConfig *config.Loader) (err error) {
	handler, data, closeData, err := openData(vault, bucket)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeData()) }()

	cfg, err := llmConfig.Load(os.LookupEnv)
	if err != nil {
		return fmt.Errorf("LLM settings: %w", err)
	}
	var generator chat.Generator // モデルがなければnilのままにし、Claudeだけが答える
	if cfg.Model == "" {
		slog.Info("no local model: Claude answers every message")
	} else {
		// 読み込みは中断できないため、シグナルを捕捉する前に行い、Ctrl+Cで終了できるようにする。
		slog.Info("loading model", "path", cfg.Model)
		engine, openErr := llm.Open(cfg)
		if openErr != nil {
			return openErr
		}
		defer func() { err = errors.Join(err, engine.Close()) }()
		slog.Info("model loaded", "name", engine.ModelName(), "context_size", engine.ContextSize())
		generator = engine
	}

	claudeConfig.Data = data
	delegate, err := claude.New(claudeConfig)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, delegate.Close()) }()

	runner := newRunner(handler, delegate)
	var worker chat.Worker // nilなら、このプロセスの中で作業を進める
	if job != "" {
		if bucket == "" {
			return fmt.Errorf("-job needs -bucket (%s)", bucketEnv)
		}
		launcher, err := cloudrun.OpenJob(context.Background(), job)
		if err != nil {
			return err
		}
		worker = &chat.JobWorker{
			Sessions: handler.Sessions, Log: delegate.Log, Data: data, Launch: launcher.Launch, Timing: chat.DefaultTiming(),
		}
	}
	conversations := chat.New(chat.Config{Runner: runner, Generator: generator, Settings: delegate.Settings, Worker: worker})
	defer conversations.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	handler.Chat, handler.Static, handler.GoogleClientID = conversations, web.Dist(), googleClientID
	handler.Delegate, handler.ClaudeSettings = delegate, delegate.Settings
	handler.Log, handler.Workspaces = delegate.Log, delegate.Workspaces
	// Cloud Runは、HTTP/2で受けるサービスにだけ、32MiBより大きいリクエストを届ける。
	// TLSはCloud Runが終端するため、暗号化していないHTTP/2も受け付ける。
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	srv := &http.Server{
		Addr:              addr,
		Handler:           server.New(handler),
		Protocols:         protocols,
		ReadHeaderTimeout: 10 * time.Second,
		// 終了時に生成中の応答を打ち切り、そこまでの内容を保存させる。
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()
	slog.Info("listening", "url", "http://"+addr, "data", cmp.Or(bucket, vault))

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		conversations.Close() // 作業を止めて保存し、経過を流している接続を終わらせる
		return srv.Shutdown(shutdownCtx)
	}
}

// openData は、会話などの保存先を開き、server.Config のうち保存先に関わる項目を埋めて返す。
func openData(vault, bucket string) (cfg server.Config, data storage.Store, closeData func() error, err error) {
	if bucket != "" {
		b, err := storage.OpenBucket(context.Background(), bucket)
		if err != nil {
			return cfg, nil, nil, err
		}
		sessions := session.NewBucketRepository(b)
		return server.Config{
			Sessions: sessions, Attachments: session.NewBucketAttachmentStore(b), Profiles: profile.NewStoreRepository(b),
			StorageName: "Cloud Storage", Notes: sessions,
		}, b, b.Close, nil
	}
	if vault == "" {
		return cfg, nil, nil, fmt.Errorf("where to save is required: set -vault (%s) or -bucket (%s)", vaultEnv, bucketEnv)
	}
	sessions, err := session.NewVaultRepository(vault)
	if err != nil {
		return cfg, nil, nil, err
	}
	dir := storage.NewDir(vault)
	return server.Config{
		Sessions: sessions, Attachments: session.NewVaultAttachmentStore(vault), Profiles: profile.NewStoreRepository(dir),
		StorageName: "Vault",
	}, dir, func() error { return nil }, nil
}
