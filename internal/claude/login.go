package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	linux "github.com/goccy/go-linux"
)

const (
	loginTimeout    = 10 * time.Minute
	loginURLTimeout = 30 * time.Second
	openURLProgram  = "/usr/local/bin/open-url"
)

// Account はClaudeへのログインの状況。
type Account struct {
	LoggedIn bool   `json:"loggedIn"`
	Email    string `json:"email,omitempty"`
	// Plan は契約の種類。APIの従量課金なら空。
	Plan string `json:"plan,omitempty"`
	// Pending は、ブラウザでの認証を待っていること。
	Pending bool `json:"pending,omitempty"`
}

// LoginMethod はログインに使うアカウントの種類。
type LoginMethod string

const (
	LoginClaude LoginMethod = "claudeai"
	// LoginConsole はAPIの従量課金で使う。
	LoginConsole LoginMethod = "console"
)

type loginAttempt struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// Account はログインの状況を返す。VMの中のClaude Codeに尋ね、結果を覚えておく。
func (c *Client) Account(ctx context.Context) (Account, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.account == nil {
		account, err := c.readAccount(ctx)
		if err != nil {
			return Account{}, err
		}
		c.account = &account
	}
	account := *c.account
	account.Pending = c.login != nil
	return account, nil
}

func (c *Client) readAccount(ctx context.Context) (Account, error) {
	res, err := c.exec(ctx, "auth", "status")
	if err != nil {
		return Account{}, fmt.Errorf("read claude account: %w", err)
	}
	var status struct {
		LoggedIn bool   `json:"loggedIn"`
		Email    string `json:"email"`
		Plan     string `json:"subscriptionType"`
	}
	// 未ログインなら終了コードは1だが、同じ形のJSONを返す。
	if err := json.Unmarshal([]byte(res.Stdout), &status); err != nil {
		return Account{}, fmt.Errorf("read claude account: exit code %d: %s: %w", res.ExitCode, strings.TrimSpace(res.Stderr), err)
	}
	return Account{LoggedIn: status.LoggedIn, Email: status.Email, Plan: status.Plan}, nil
}

func (c *Client) exec(ctx context.Context, args ...string) (linux.Result, error) {
	vm, err := c.startMachine(claudeOnlyGate(ctx), guest{})
	if err != nil {
		return linux.Result{}, err
	}
	res, err := vm.Exec(ctx, vm.claude, args...)
	return res, errors.Join(err, vm.Close())
}

// Logout はログイン情報を消す。
func (c *Client) Logout(ctx context.Context) error {
	c.cancelLogin()
	c.closeIdle()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.account = nil
	res, err := c.exec(ctx, "auth", "logout")
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("claude auth logout: exit code %d", res.ExitCode)
	}
	return err
}

// Login はClaude Codeの /login と同じ、ブラウザでの認証を始め、開くべきURLを返す。
//
// 認証が終わると、ブラウザはlocalhostに戻ってくる。同じ番号のポートをVMの中へつないで受け取る。
func (c *Client) Login(ctx context.Context, method LoginMethod) (string, error) {
	if method != LoginClaude && method != LoginConsole {
		return "", ErrInvalidSettings
	}
	c.cancelLogin()
	c.closeIdle()

	loginCtx, cancel := context.WithTimeout(context.Background(), loginTimeout)
	urls := make(chan string, 1)
	vm, err := c.startMachine(claudeOnlyGate(loginCtx), guest{programs: []linux.Program{{
		Path: openURLProgram,
		Run: func(_ context.Context, p *linux.Process) int {
			if args := p.Args(); len(args) > 1 {
				select {
				case urls <- args[len(args)-1]:
				default:
				}
			}
			return 0
		},
	}}})
	if err != nil {
		cancel()
		return "", err
	}
	cmd := vm.Command(vm.claude, "auth", "login", "--"+string(method))
	cmd.Env = []string{"BROWSER=" + openURLProgram}
	// 入力が終わると、コードの貼り付けをあきらめて終了する。使わないが、開いたままにする。
	stdin, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start(loginCtx)
	}
	if err != nil {
		cancel()
		return "", errors.Join(fmt.Errorf("start claude auth login: %w", err), vm.Close())
	}

	attempt := &loginAttempt{cancel: cancel, done: make(chan struct{})}
	c.mu.Lock()
	c.login = attempt
	c.mu.Unlock()
	go func() {
		defer close(attempt.done)
		defer cancel()
		// Claude Codeだけを止めても、子プロセスが残って終わらないことがあるため、VMごと止める。
		defer context.AfterFunc(loginCtx, func() { _ = vm.Close() })()
		waitErr := cmd.Wait()
		if err := errors.Join(waitErr, stdin.Close(), vm.Close()); err != nil && loginCtx.Err() == nil {
			slog.Error("claude login", "error", err)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.account = nil // 次に尋ねられたときに読み直す
		if c.login == attempt {
			c.login = nil
		}
	}()

	select {
	case raw := <-urls:
		if err := publishCallback(vm, raw); err != nil {
			cancel()
			return "", err
		}
		return raw, nil
	case <-attempt.done:
		return "", errors.New("claude auth login ended before showing the login page")
	case <-time.After(loginURLTimeout):
		cancel()
		return "", errors.New("claude auth login did not show the login page")
	case <-ctx.Done():
		cancel()
		return "", ctx.Err()
	}
}

// publishCallback は、ログインページのURLを確かめ、戻り先のポートをこのパソコンにも開く。
func publishCallback(vm *machine, raw string) error {
	port, err := callbackPort(raw)
	if err != nil {
		return err
	}
	address := net.JoinHostPort("127.0.0.1", port)
	if _, err := vm.Publish("tcp", address, address); err != nil {
		return fmt.Errorf("listen for the login callback: %w", err)
	}
	return nil
}

func callbackPort(raw string) (string, error) {
	page, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("parse login page: %w", err)
	}
	host := page.Hostname()
	trusted := slices.ContainsFunc([]string{"claude.ai", "claude.com", "anthropic.com"}, func(domain string) bool {
		return host == domain || strings.HasSuffix(host, "."+domain)
	})
	callback, err := url.Parse(page.Query().Get("redirect_uri"))
	if err != nil || page.Scheme != "https" || !trusted || callback.Hostname() != "localhost" || callback.Port() == "" {
		return "", errors.New("unexpected login page")
	}
	return callback.Port(), nil
}

func (c *Client) cancelLogin() {
	c.mu.Lock()
	attempt := c.login
	c.mu.Unlock()
	if attempt != nil {
		attempt.cancel()
		<-attempt.done
	}
}
