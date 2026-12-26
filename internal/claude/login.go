package claude

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	loginTimeout     = 10 * time.Minute
	loginURLTimeout  = time.Minute
	loginCodeTimeout = time.Minute
	logoutTimeout    = 30 * time.Second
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
		err := readConfig(configDir, name, v)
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

// Logout はログイン情報を消す。作業環境は起動しない。
func (c *Client) Logout(ctx context.Context) error {
	c.cancelLogin()
	c.closeIdle()
	c.loadLogin()
	home, err := c.newAuthHome()
	if err != nil {
		return err
	}
	remaining, err := home.logout(ctx, c.configDir)
	if err == nil {
		err = writeLogin(c.configDir, remaining)
	}
	c.saveLogin()
	return errors.Join(err, home.close())
}

// logout は、configDirのログイン情報でログアウトし、残ったものを返す。
func (h *authHome) logout(ctx context.Context, configDir string) ([]byte, error) {
	login, err := readLogin(configDir)
	if err != nil || login == nil {
		return nil, nil // 読めなければ、Claude Codeにも使えない。消すだけでよい
	}
	if err := writeLogin(h.configDir(), login); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, logoutTimeout)
	defer cancel()
	if err := h.command(ctx, "auth", "logout").Run(); err != nil {
		return nil, fmt.Errorf("claude auth logout: %w", err)
	}
	return readLogin(h.configDir())
}

// Login はClaude Codeの /login と同じ、ブラウザでの認証を始め、開くべきURLを返す。作業環境は起動しない。
//
// 認証が終わると、ブラウザはlocalhostに戻り、待っているClaude Codeが受け取る。
// ブラウザが別のパソコンにあると戻ってこられないので、代わりにコードを表示するページのURLを返す。
// 表示されたコードは SubmitLoginCode に渡す。
func (c *Client) Login(ctx context.Context, method LoginMethod) (string, error) {
	if method != LoginClaude && method != LoginConsole {
		return "", ErrInvalidSettings
	}
	c.cancelLogin()
	c.closeIdle()
	home, err := c.newAuthHome()
	if err != nil {
		return "", err
	}

	loginCtx, cancel := context.WithTimeout(context.Background(), loginTimeout)
	pages := make(chan string, 1)
	cmd := home.command(loginCtx, "auth", "login", "--"+string(method))
	if c.remoteLogin {
		// ブラウザに渡すURLはlocalhostに戻る。コードを表示するほうは、開かなかったときのために標準出力に出る。
		cmd.Stdout = &pageFinder{found: func(page string) { pages <- page }}
	}
	// 入力が終わると、コードの貼り付けをあきらめて終了する。使わないときも、開いたままにする。
	stdin, err := cmd.StdinPipe()
	if err == nil {
		err = home.prepareLogin(loginCtx)
	}
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		cancel()
		return "", errors.Join(fmt.Errorf("start claude auth login: %w", err), home.close())
	}
	if !c.remoteLogin {
		go func() {
			if page := home.waitForPage(loginCtx); page != "" {
				pages <- page
			}
		}()
	}

	attempt := &loginAttempt{cancel: cancel, stdin: stdin, needsCode: c.remoteLogin, done: make(chan struct{})}
	c.mu.Lock()
	c.login = attempt
	c.mu.Unlock()
	go func() {
		defer close(attempt.done)
		defer cancel()
		err := cmd.Wait()
		if err == nil {
			err = c.adoptLogin(loginCtx, home)
		}
		if err := errors.Join(err, home.close()); err != nil && !errors.Is(loginCtx.Err(), context.Canceled) {
			slog.Error("claude login", "error", err)
		}
		attempt.err = err
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.login == attempt {
			c.login = nil
		}
	}()

	select {
	case page := <-pages:
		if err := checkLoginPage(page, c.remoteLogin); err != nil {
			cancel()
			return "", err
		}
		return page, nil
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

// adoptLogin は、終わったログインの情報を、作業環境が使う場所に移す。
func (c *Client) adoptLogin(ctx context.Context, home *authHome) error {
	login, err := home.login(ctx)
	if err != nil {
		return err
	}
	data, err := login.encode()
	if err != nil {
		return err
	}
	if data == nil {
		return errors.New("claude auth login did not save the login")
	}
	if err := writeLogin(c.configDir, data); err != nil {
		return err
	}
	c.saveLogin()
	return nil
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
		if _, exited := errors.AsType[*exec.ExitError](attempt.err); exited {
			return ErrLoginRejected
		}
		return attempt.err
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

// checkLoginPage は、Anthropicのページであることと、このパソコンに戻ってくることを確かめる。
func checkLoginPage(raw string, remote bool) error {
	page, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("parse login page: %w", err)
	}
	host := page.Hostname()
	trusted := slices.ContainsFunc([]string{"claude.ai", "claude.com", "anthropic.com"}, func(domain string) bool {
		return host == domain || strings.HasSuffix(host, "."+domain)
	})
	if page.Scheme != "https" || !trusted {
		return errors.New("unexpected login page")
	}
	if remote {
		return nil
	}
	callback, err := url.Parse(page.Query().Get("redirect_uri"))
	if err != nil || callback.Hostname() != "localhost" || callback.Port() == "" {
		return errors.New("the login page does not come back to this computer")
	}
	return nil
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
