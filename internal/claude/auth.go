package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// authEnv は、作業環境の外で動かすClaude Codeに引き継ぐ環境変数。GitHubのトークンやAPIのキーは渡さない。
var authEnv = []string{
	"PATH", "TMPDIR", "USER", "LOGNAME", "LANG", "LC_ALL",
	"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy",
	"SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS",
}

// browserScript は、ブラウザの代わりに呼ばれ、開くページのURLを隣のファイルに書き出す。
const browserScript = "#!/bin/sh\nprintf %s \"$1\" > \"$0.tmp\" && mv \"$0.tmp\" \"$0.url\"\n"

// credentialsService は、Mac版がログイン情報をKeychainに保存する名前の先頭。後ろに設定の置き場所のハッシュが付く。
const credentialsService = "Claude Code-credentials"

var keychainService = regexp.MustCompile(`"svce"<blob>="(Claude Code[^"]*)"`)

// authHome は、ログインとログアウトを、作業環境を起動せずに済ませるための使い捨てのホーム。
//
// 作業環境のプログラムは configDir に書き込める。そこを使って外でClaude Codeを動かすと、仕込まれた設定の
// コマンドが隔離の外で動いてしまう。何もない場所で動かし、ログイン情報だけを受け渡す。
// 普段の ~/.claude とKeychainにも触れない。
type authHome struct {
	dir    string
	claude string
}

func (c *Client) newAuthHome() (*authHome, error) {
	claude, err := c.env.native()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "claude-auth-")
	if err != nil {
		return nil, err
	}
	h := &authHome{dir: dir, claude: claude}
	if err := os.Mkdir(h.configDir(), 0o700); err != nil {
		return nil, errors.Join(err, h.close())
	}
	return h, nil
}

func (h *authHome) configDir() string { return filepath.Join(h.dir, "config") }
func (h *authHome) browser() string   { return filepath.Join(h.dir, "open-url") }
func (h *authHome) close() error      { return os.RemoveAll(h.dir) }

// keychain は、このホームだけで使うKeychain。login という名前は、macOSが普段のKeychainと同じように扱うため使わない。
func (h *authHome) keychain() string { return filepath.Join(h.dir, "claude-auth.keychain-db") }

func (h *authHome) env() []string {
	env := []string{
		"HOME=" + h.dir, "CLAUDE_CONFIG_DIR=" + h.configDir(), "BROWSER=" + h.browser(),
		"DISABLE_AUTOUPDATER=1", "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1",
	}
	for _, name := range authEnv {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func (h *authHome) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, h.claude, args...)
	cmd.Dir, cmd.Env = h.dir, h.env()
	cmd.WaitDelay = time.Second // 子プロセスが出力をつかんだまま残っても、待ち続けない
	return cmd
}

// prepareLogin は、ブラウザの代わりと、Macではログイン情報の保存先になるKeychainを用意する。
func (h *authHome) prepareLogin(ctx context.Context) error {
	if err := os.WriteFile(h.browser(), []byte(browserScript), 0o700); err != nil {
		return err
	}
	if runtime.GOOS != "darwin" {
		return nil
	}
	// 既定のKeychainの設定は、HOMEの下に保存される。
	if err := os.MkdirAll(filepath.Join(h.dir, "Library", "Preferences"), 0o700); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"create-keychain", "-p", "", h.keychain()}, // 作った直後は、ロックされていない
		{"set-keychain-settings", h.keychain()},     // 認証を待つ間に、自動でロックさせない
		{"default-keychain", "-s", h.keychain()},
	} {
		if _, err := h.security(ctx, args...); err != nil {
			return err
		}
	}
	return nil
}

func (h *authHome) security(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/security", args...)
	cmd.Env = h.env()
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("security %s: %w", args[0], err)
	}
	return out, nil
}

// waitForPage は、ブラウザで開くページのURLが書き出されるのを待つ。
func (h *authHome) waitForPage(ctx context.Context) string {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		if page, err := os.ReadFile(h.browser() + ".url"); err == nil {
			return string(page)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return ""
		}
	}
}

// login は、保存されたログイン情報を、作業環境のLinux版が読める形にまとめる。
func (h *authHome) login(ctx context.Context) (savedLogin, error) {
	login, err := collectLogin(h.configDir())
	if err != nil || runtime.GOOS != "darwin" {
		return login, err
	}
	if _, err := os.Stat(h.keychain()); err != nil {
		return login, nil // Keychainを用意していない
	}
	items, err := h.security(ctx, "dump-keychain", h.keychain()) // 名前だけで、中身は含まない
	if err != nil {
		return login, err
	}
	for _, m := range keychainService.FindAllSubmatch(items, -1) {
		service := string(m[1])
		value, err := h.security(ctx, "find-generic-password", "-s", service, "-w", h.keychain())
		if err != nil {
			return login, err
		}
		value = bytes.TrimSpace(value)
		if strings.HasPrefix(service, credentialsService) {
			if !json.Valid(value) {
				return login, errors.New("unexpected credentials in the keychain")
			}
			login.Credentials = value
			continue
		}
		// APIの従量課金のキー。Linux版は .claude.json に保存する。
		key, err := json.Marshal(string(value))
		if err != nil {
			return login, err
		}
		if login.Account == nil {
			login.Account = map[string]json.RawMessage{}
		}
		login.Account["primaryApiKey"] = key
	}
	return login, nil
}
