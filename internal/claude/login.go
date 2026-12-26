package claude

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	linux "github.com/goccy/go-linux"
)

const (
	loginTimeout = 10 * time.Minute
	// loginURLTimeout と loginCodeTimeout は、Claude Codeの応答を待つ時間。x86のホストでは数十秒かかる。
	loginURLTimeout  = 2 * time.Minute
	loginCodeTimeout = 2 * time.Minute
	openURLProgram   = "/usr/local/bin/open-url"
	maxLoginCode     = 4096
)

var (
	// ErrInvalidLoginCode は、貼り付けたコードが途中で切れているなど、形が合わないことを表す。貼り直せる。
	ErrInvalidLoginCode = errors.New("invalid login code")
	// ErrNotLoggingIn は、コードを待っているログインがないことを表す。
	ErrNotLoggingIn = errors.New("no login is waiting for a code")
	// ErrLoginRejected は、コードが認められなかったことを表す。ログインを最初からやり直す必要がある。
	ErrLoginRejected = errors.New("claude auth login did not accept the code")

	loginCodePattern = regexp.MustCompile(`^[^\s#]+#[^\s#]+$`)
	loginPagePattern = regexp.MustCompile(`(https://\S+)\s`)
)

// Account はClaudeへのログインの状況。
type Account struct {
	LoggedIn bool   `json:"loggedIn"`
	Email    string `json:"email,omitempty"`
	// Plan は契約の種類。APIの従量課金なら空。
	Plan string `json:"plan,omitempty"`
	// Pending は、ブラウザでの認証を待っていること。
	Pending bool `json:"pending,omitempty"`
	// NeedsCode は、認証の後に表示されるコードを SubmitLoginCode で渡す必要があること。
	NeedsCode bool `json:"needsCode,omitempty"`
}

// LoginMethod はログインに使うアカウントの種類。
type LoginMethod string

const (
	LoginClaude LoginMethod = "claudeai"
	// LoginConsole はAPIの従量課金で使う。
	LoginConsole LoginMethod = "console"
)

type loginAttempt struct {
	cancel    context.CancelFunc
	stdin     io.Writer
	needsCode bool
	done      chan struct{}
	err       error // doneが閉じた後に読む
}

// Claude Codeがログイン情報を保存するファイル。
const (
	credentialsFile = ".credentials.json"
	accountFile     = ".claude.json"
)

// Account はログインの状況を返す。
func (c *Client) Account() Account {
	account := readAccount(c.configDir)
	c.mu.Lock()
	defer c.mu.Unlock()
	account.Pending = c.login != nil
	account.NeedsCode = c.login != nil && c.login.needsCode
	return account
}

// readAccount は、Claude Codeが保存したログイン情報を直接読む。
// claude auth status に尋ねると、そのために4GiBのメモリを確保してVMを起動することになる。
//
// 形式は公開されておらず、Claude Codeの更新で変わることがある（2.1.358で確認した）。読み取れないときは、
// ログイン済みとして扱う。違っていれば、作業を始めたときにClaude Codeがエラーを返し、ログインを促せる。
func readAccount(configDir string) Account {
	var credentials struct {
		OAuth struct {
			AccessToken string   `json:"accessToken"`
			Scopes      []string `json:"scopes"`
			Plan        string   `json:"subscriptionType"`
		} `json:"claudeAiOauth"`
	}
	var config struct {
		APIKey  string `json:"primaryApiKey"`
		Account struct {
			Email string `json:"emailAddress"`
		} `json:"oauthAccount"`
	}
	read := func(name string, v any) error {
		err := readJSON(filepath.Join(configDir, name), v)
		if errors.Is(err, fs.ErrNotExist) {
			return nil // まだログインしていない
		}
		return err
	}
	err := errors.Join(read(credentialsFile, &credentials), read(accountFile, &config))
	oauth := credentials.OAuth
	switch {
	case oauth.AccessToken != "" && slices.Contains(oauth.Scopes, "user:inference"):
		return Account{LoggedIn: true, Email: config.Account.Email, Plan: oauth.Plan}
	case config.APIKey != "":
		return Account{LoggedIn: true, Email: config.Account.Email}
	case err != nil:
		slog.Warn("read claude account", "error", err)
		return Account{LoggedIn: true, Email: config.Account.Email}
	}
	return Account{}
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
	res, err := c.exec(ctx, "auth", "logout")
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("claude auth logout: exit code %d", res.ExitCode)
	}
	c.saveLogin()
	return err
}

// Login はClaude Codeの /login と同じ、ブラウザでの認証を始め、開くべきURLを返す。
//
// 認証が終わると、ブラウザはlocalhostに戻ってくる。同じ番号のポートをVMの中へつないで受け取る。
// ブラウザが別のパソコンにあると戻ってこられないので、代わりにコードを表示するページのURLを返す。
// 表示されたコードは SubmitLoginCode に渡す。
func (c *Client) Login(ctx context.Context, method LoginMethod) (string, error) {
	if method != LoginClaude && method != LoginConsole {
		return "", ErrInvalidSettings
	}
	c.cancelLogin()
	c.closeIdle()

	loginCtx, cancel := context.WithTimeout(context.Background(), loginTimeout)
	urls := make(chan string, 1)
	found := func(page string) {
		select {
		case urls <- page:
		default:
		}
	}
	vm, err := c.startMachine(claudeOnlyGate(loginCtx), guest{programs: []linux.Program{{
		Path: openURLProgram,
		Run: func(_ context.Context, p *linux.Process) int {
			if args := p.Args(); len(args) > 1 && !c.remoteLogin {
				found(args[len(args)-1])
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
	if c.remoteLogin {
		// ブラウザに渡すURLはlocalhostに戻る。コードを表示するほうは、開かなかったときのために標準出力に出る。
		cmd.Stdout = &pageFinder{found: found}
	}
	// 入力が終わると、コードの貼り付けをあきらめて終了する。使わないときも、開いたままにする。
	stdin, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start(loginCtx)
	}
	if err != nil {
		cancel()
		return "", errors.Join(fmt.Errorf("start claude auth login: %w", err), vm.Close())
	}

	attempt := &loginAttempt{cancel: cancel, stdin: stdin, needsCode: c.remoteLogin, done: make(chan struct{})}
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
		attempt.err = waitErr
		c.saveLogin()
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.login == attempt {
			c.login = nil
		}
	}()

	select {
	case raw := <-urls:
		if c.remoteLogin {
			_, err = trustedLoginPage(raw)
		} else {
			err = publishCallback(vm, raw)
		}
		if err != nil {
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

// SubmitLoginCode は、認証の後に表示されたコードをClaude Codeに渡し、ログインが終わるまで待つ。
func (c *Client) SubmitLoginCode(ctx context.Context, code string) error {
	c.mu.Lock()
	attempt := c.login
	c.mu.Unlock()
	if attempt == nil || !attempt.needsCode {
		return ErrNotLoggingIn
	}
	// 途中で切れたコードを渡すと、Claude Codeは終わらずに待ち続ける。
	code = strings.TrimSpace(code)
	if len(code) > maxLoginCode || !loginCodePattern.MatchString(code) {
		return ErrInvalidLoginCode
	}
	if _, err := io.WriteString(attempt.stdin, code+"\n"); err != nil {
		attempt.cancel()
		return fmt.Errorf("send the login code: %w", err)
	}
	select {
	case <-attempt.done:
		if attempt.err != nil {
			return ErrLoginRejected
		}
		return nil
	case <-time.After(loginCodeTimeout):
		attempt.cancel()
		return errors.New("claude auth login did not answer to the code")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// pageFinder は、Claude Codeの出力から、最初に現れたURLを探す。
type pageFinder struct {
	found func(page string)
	seen  []byte
	done  bool
}

func (w *pageFinder) Write(p []byte) (int, error) {
	if w.done {
		return len(p), nil
	}
	w.seen = append(w.seen, p...)
	if m := loginPagePattern.FindSubmatch(w.seen); m != nil {
		w.done, w.seen = true, nil
		w.found(string(m[1]))
	}
	return len(p), nil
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
	page, err := trustedLoginPage(raw)
	if err != nil {
		return "", err
	}
	callback, err := url.Parse(page.Query().Get("redirect_uri"))
	if err != nil || callback.Hostname() != "localhost" || callback.Port() == "" {
		return "", errors.New("unexpected login page")
	}
	return callback.Port(), nil
}

// trustedLoginPage は、Anthropicのページであることを確かめる。
func trustedLoginPage(raw string) (*url.URL, error) {
	page, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse login page: %w", err)
	}
	host := page.Hostname()
	trusted := slices.ContainsFunc([]string{"claude.ai", "claude.com", "anthropic.com"}, func(domain string) bool {
		return host == domain || strings.HasSuffix(host, "."+domain)
	})
	if page.Scheme != "https" || !trusted {
		return nil, errors.New("unexpected login page")
	}
	return page, nil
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
