// Command server はWeb UIとAPIを配信するサーバーを起動する。
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/profile"
	"github.com/o-ga09/go-llama-chat/internal/server"
	"github.com/o-ga09/go-llama-chat/internal/session"
	"github.com/o-ga09/go-llama-chat/internal/stubllm"
	"github.com/o-ga09/go-llama-chat/web"
)

const (
	vaultEnv          = "GO_LLAMA_CHAT_VAULT"
	googleClientIDEnv = "GO_LLAMA_CHAT_GOOGLE_CLIENT_ID"
	shutdownTimeout   = 5 * time.Second
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "listen address")
	vault := flag.String("vault", os.Getenv(vaultEnv), "vault directory for chat history (env: "+vaultEnv+")")
	googleClientID := flag.String("google-client-id", os.Getenv(googleClientIDEnv),
		"OAuth client ID for importing the name and icon from a Google account (env: "+googleClientIDEnv+")")
	flag.Parse()

	if err := run(*addr, *vault, *googleClientID); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run(addr, vault, googleClientID string) error {
	if vault == "" {
		return fmt.Errorf("vault directory is required: set -vault or %s", vaultEnv)
	}
	sessions, err := session.NewVaultRepository(vault)
	if err != nil {
		return err
	}

	// LLM実行コア（#1）ができたら、ここを差し替える。
	generator := stubllm.Echo{}
	slog.Warn("LLM core is not connected; replies come from the development stub")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := &http.Server{
		Addr: addr,
		Handler: server.New(server.Config{
			Sessions:       sessions,
			Profiles:       profile.NewVaultRepository(vault),
			Generator:      generator,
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
