package claude

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/atomicfile"
)

const (
	savedLoginName = "login.json"
	savedHomeName  = "settings.tar.gz"
)

// saveInterval は、作業中に更新されたログイン情報を保存する間隔。
var saveInterval = 10 * time.Second

// accountKeys は、.claude.json のうちログインに関係する項目。ほかは作業のたびに変わる記録なので保存しない。
var accountKeys = []string{"oauthAccount", "primaryApiKey", "customApiKeyResponses"}

// savedState は、ディスクが残らない環境で、ログイン情報と普段の設定を残しておく場所。
//
// オブジェクトストレージをマウントしたフォルダーを想定し、小さなファイルを並べず、それぞれ1つにまとめる。
type savedState struct {
	dir string // 空なら使わない

	mu    sync.Mutex
	login []byte      // 最後に保存したか、取り出したログイン情報。なければnil
	home  fs.FileInfo // 最後に取り出した設定。Client.homeMu で守る
}

type savedLogin struct {
	Credentials json.RawMessage            `json:"credentials,omitempty"`
	Account     map[string]json.RawMessage `json:"account,omitempty"`
}

// encode は、保存する形にする。ログイン情報がなければnilを返す。
func (l savedLogin) encode() ([]byte, error) {
	if l.Credentials == nil && l.Account == nil {
		return nil, nil
	}
	return json.Marshal(l)
}

// readConfig は、設定の置き場所にあるJSONを読む。
//
// 作業環境のプログラムは、ここにホストのファイルを指すリンクを作れる。リンクの先を読んで書き戻すと、
// 隔離の外のファイルを見せてしまうため、この場所の外には出ない。
func readConfig(configDir, name string, v any) error {
	root, err := os.OpenRoot(configDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile(name)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("decode %s: %w", name, err)
	}
	return nil
}

// collectLogin は、Claude Codeが保存したログイン情報を集める。
func collectLogin(configDir string) (savedLogin, error) {
	var login savedLogin
	var config map[string]json.RawMessage
	for name, v := range map[string]any{credentialsFile: &login.Credentials, accountFile: &config} {
		if err := readConfig(configDir, name, v); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return savedLogin{}, err
		}
	}
	for _, key := range accountKeys {
		if value, ok := config[key]; ok {
			if login.Account == nil {
				login.Account = map[string]json.RawMessage{}
			}
			login.Account[key] = value
		}
	}
	return login, nil
}

func readLogin(configDir string) ([]byte, error) {
	login, err := collectLogin(configDir)
	if err != nil {
		return nil, err
	}
	return login.encode()
}

// writeLogin は、savedLogin.encode の結果を元の形に戻す。nilなら、ログイン情報を消す。
func writeLogin(configDir string, data []byte) error {
	var login savedLogin
	if data != nil {
		if err := json.Unmarshal(data, &login); err != nil {
			return fmt.Errorf("decode saved login: %w", err)
		}
	}
	var config map[string]json.RawMessage
	if err := readConfig(configDir, accountFile, &config); err != nil || config == nil {
		config = map[string]json.RawMessage{} // まだないか、読めないなら作り直す
	}
	for _, key := range accountKeys {
		delete(config, key)
		if value, ok := login.Account[key]; ok {
			config[key] = value
		}
	}
	account, err := json.Marshal(config)
	if err != nil {
		return err
	}
	return errors.Join(
		writeOrRemove(filepath.Join(configDir, credentialsFile), login.Credentials),
		atomicfile.Write(filepath.Join(configDir, accountFile), account),
	)
}

func writeOrRemove(path string, data []byte) error {
	if data != nil {
		return atomicfile.Write(path, data)
	}
	if err := os.Remove(path); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// saveLogin は、ログイン情報が変わっていれば保存する。Claude Codeは、作業中にもトークンを更新する。
func (c *Client) saveLogin() {
	if c.saved.dir == "" {
		return
	}
	c.saved.mu.Lock()
	defer c.saved.mu.Unlock()
	if err := c.saved.saveLogin(c.configDir); err != nil {
		slog.Error("save claude login", "error", err)
	}
}

func (s *savedState) saveLogin(configDir string) error {
	login, err := readLogin(configDir)
	if err != nil {
		return err // Claude Codeが書き込んでいる途中。次の機会に保存する
	}
	if bytes.Equal(login, s.login) {
		return nil
	}
	if err := writeOrRemove(filepath.Join(s.dir, savedLoginName), login); err != nil {
		return err
	}
	s.login = login
	return nil
}

// loadLogin は、別のマシンで変わったログイン情報を取り出す。まだ保存していない変更があれば、そちらを残す。
func (c *Client) loadLogin() {
	if c.saved.dir == "" {
		return
	}
	c.saved.mu.Lock()
	defer c.saved.mu.Unlock()
	err := c.saved.saveLogin(c.configDir)
	if err == nil {
		err = c.saved.loadLogin(c.configDir)
	}
	if err != nil {
		slog.Error("load claude login", "error", err)
	}
}

func (s *savedState) loadLogin(configDir string) error {
	login, err := os.ReadFile(filepath.Join(s.dir, savedLoginName))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if bytes.Equal(login, s.login) {
		return nil
	}
	if err := writeLogin(configDir, login); err != nil {
		return err
	}
	s.login = login
	return nil
}

// openSaved は、保存先を用意し、前に保存したものを取り出す。
func (c *Client) openSaved() error {
	if c.saved.dir == "" {
		return nil
	}
	if err := os.MkdirAll(c.saved.dir, 0o700); err != nil {
		return fmt.Errorf("open claude store: %w", err)
	}
	if err := errors.Join(c.saved.loadLogin(c.configDir), c.loadHome()); err != nil {
		slog.Error("load saved claude state", "error", err) // ログインし直せば使える
	}
	c.background.Go(func() {
		ticker := time.NewTicker(saveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				c.saveLogin()
			case <-c.stop:
				return
			}
		}
	})
	return nil
}

// loadHome は、SaveHome で保存した設定が変わっていれば、~/.claude と同じ形に取り出す。
func (c *Client) loadHome() error {
	if c.saved.dir == "" {
		return nil
	}
	f, err := os.Open(filepath.Join(c.saved.dir, savedHomeName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if old := c.saved.home; old != nil && old.Size() == info.Size() && old.ModTime().Equal(info.ModTime()) {
		return nil
	}
	target := filepath.Dir(c.userDir)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(target), ".tmp-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	root, err := os.OpenRoot(tmp)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := extract(root, f, ""); err != nil {
		return fmt.Errorf("extract saved claude settings: %w", err)
	}
	if err := os.RemoveAll(target); err != nil {
		return err
	}
	c.saved.home = info
	return os.Rename(tmp, target)
}

// syncUserSettings は、普段のClaude Codeの設定と、画面から登録したものを作業環境に写す。一部を写せなくても、作業はできる。
func (c *Client) syncUserSettings() {
	registered, err := c.registered(context.Background())
	c.homeMu.Lock()
	defer c.homeMu.Unlock()
	if err := errors.Join(err, c.loadHome(), syncHome(c.userDir, c.configDir, false, registered)); err != nil {
		slog.Warn("copy claude settings", "error", err)
	}
}

// SaveHome は、普段のClaude Codeの設定のうち作業環境で使うものを、cfg.Store に保存する。
//
// 前に保存したものは丸ごと置き換えるため、手元で消したものは保存先からも消える。
func SaveHome(cfg Config) (err error) {
	if cfg.Store == "" {
		return errors.New("claude store is required")
	}
	if _, err := os.Stat(cfg.UserDir); err != nil {
		return fmt.Errorf("find claude settings: %w", err)
	}
	tmp, err := os.MkdirTemp("", "claude-settings-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()
	servers, skipped := portableMCPServers(cfg.UserMCP)
	config, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		return err
	}
	if err := errors.Join(
		syncHome(cfg.UserDir, filepath.Join(tmp, ".claude"), true, nil),
		os.WriteFile(filepath.Join(tmp, ".claude.json"), config, 0o600),
		os.MkdirAll(cfg.Store, 0o700),
	); err != nil {
		return err
	}
	r, w := io.Pipe()
	go func() {
		gz := gzip.NewWriter(w)
		archive := tar.NewWriter(gz)
		w.CloseWithError(errors.Join(archive.AddFS(os.DirFS(tmp)), archive.Close(), gz.Close()))
	}()
	target := filepath.Join(cfg.Store, savedHomeName)
	if err := errors.Join(atomicfile.WriteFrom(target, r), r.Close()); err != nil {
		return err
	}
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	slog.Info("saved claude settings", "path", target, "bytes", info.Size(), "mcp_servers", len(servers))
	if len(skipped) > 0 {
		slog.Warn("skipped mcp servers that run on this computer or may contain secrets", "names", skipped)
	}
	return nil
}

// portableMCPServers は、別のマシンでもそのまま使えるHTTPのMCPサーバーと、使えないものの名前を返す。
// ヘッダーやURLに秘密を含みうるものは、使えないものとして扱う。
func portableMCPServers(file string) (servers map[string]map[string]string, skipped []string) {
	servers = map[string]map[string]string{}
	for name, s := range decodeMCPServers(file) {
		u, err := url.Parse(s.URL)
		if s.URL == "" || err != nil || u.User != nil || u.RawQuery != "" || len(s.Headers) > 0 || strings.Contains(s.URL, "${") {
			skipped = append(skipped, name)
			continue
		}
		servers[name] = map[string]string{"type": "http", "url": s.URL}
	}
	slices.Sort(skipped)
	return servers, skipped
}
