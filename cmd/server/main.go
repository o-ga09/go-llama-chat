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

	"github.com/o-ga09/go-llama-chat/internal/claude"
	"github.com/o-ga09/go-llama-chat/internal/config"
	"github.com/o-ga09/go-llama-chat/internal/llm"
	"github.com/o-ga09/go-llama-chat/internal/profile"
	"github.com/o-ga09/go-llama-chat/internal/server"
	"github.com/o-ga09/go-llama-chat/internal/session"
	"github.com/o-ga09/go-llama-chat/web"
)

const (
	addrEnv           = "GO_LLAMA_CHAT_ADDR"
	vaultEnv          = "GO_LLAMA_CHAT_VAULT"
	googleClientIDEnv = "GO_LLAMA_CHAT_GOOGLE_CLIENT_ID"
	repoStoreEnv      = "GO_LLAMA_CHAT_REPO_STORE"
	claudeStoreEnv    = "GO_LLAMA_CHAT_CLAUDE_STORE"
	remoteLoginEnv    = "GO_LLAMA_CHAT_REMOTE_LOGIN"
	shutdownTimeout   = 5 * time.Second
)

func main() {
	addr := flag.String("addr", cmp.Or(os.Getenv(addrEnv), "127.0.0.1:8080"), "listen address (env: "+addrEnv+")")
	vault := flag.String("vault", os.Getenv(vaultEnv), "vault directory for chat history (env: "+vaultEnv+")")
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

	claudeConfig, err := claude.DefaultConfig(*vault)
	if err == nil {
		claudeConfig.RepoStore, claudeConfig.Store, claudeConfig.RemoteLogin = *repoStore, *claudeStore, *remoteLogin
		err = run(*addr, *vault, *googleClientID, claudeConfig, llmConfig)
	}
	if err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func prepare() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := claude.DefaultConfig("")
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
	cfg, err := claude.DefaultConfig("")
	if err != nil {
		return err
	}
	cfg.Store = store
	return claude.SaveHome(cfg)
}

func run(addr, vault, googleClientID string, claudeConfig claude.Config, llmConfig *config.Loader) (err error) {
	if vault == "" {
		return fmt.Errorf("vault directory is required: set -vault or %s", vaultEnv)
	}
	sessions, err := session.NewVaultRepository(vault)
	if err != nil {
		return err
	}

	cfg, err := llmConfig.Load(os.LookupEnv)
	if err != nil {
		return fmt.Errorf("LLM settings: %w", err)
	}
	var generator server.Generator // モデルがなければnilのままにし、Claudeだけが答える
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

	delegate, err := claude.New(claudeConfig)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, delegate.Close()) }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := &http.Server{
		Addr: addr,
		Handler: server.New(server.Config{
			Sessions:       sessions,
			Attachments:    session.NewVaultAttachmentStore(vault),
			Profiles:       profile.NewVaultRepository(vault),
			Generator:      generator,
			Delegate:       delegate,
			ClaudeSettings: delegate.Settings,
			Log:            delegate.Log,
			Workspaces:     delegate.Workspaces,
			Static:         web.Dist(),
			GoogleClientID: googleClientID,
		}),
		ReadHeaderTimeout: 10 * time.Second,
		// 終了時に生成中の応答を打ち切り、そこまでの内容を保存させる。
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()
	slog.Info("listening", "url", "http://"+addr, "vault", vault)

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}
