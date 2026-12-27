package claude

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// maxHomeFile は、写すファイル1つの上限。スキルに付いてきた動画などを除く。
const maxHomeFile = 20 << 20

var (
	// homeItems は、普段のClaude Codeの設定のうち、作業環境でも使うもの。
	// 会話の履歴やログイン情報は含めない。
	// プラグインは、入れてあるものだけを写す。カタログの中身は大きく起動が遅くなるため、目次だけを写す（syncMarketplaces）。
	// プラグインの一覧は、relocatePlugins が写す。
	homeItems = []string{
		"CLAUDE.md", "skills", "agents", "commands", "output-styles",
		"plugins/cache",
	}
	// homeRemoved は、以前の版が写していたもの。
	homeRemoved = []string{"plugins/synced", "plugins/store", "plugins/data"}
	// homeSettings は、settings.json のうち引き継ぐ項目。
	// hooks、statusLine、apiKeyHelper などホストのコマンドを動かす項目と、値に秘密を含みうるenvは引き継がない。
	homeSettings = []string{"permissions", "enabledPlugins", "extraKnownMarketplaces", "autoMode", "model", "modelSettings", "outputStyle", "language", "effortLevel"}
	// homeIgnored は写さないフォルダー。依存パッケージは、必要ならVMの中で入れ直せる。
	homeIgnored = []string{"node_modules", ".git", "__pycache__", ".venv"}
)

// homeSync は、普段のClaude Codeの設定を、作業環境の設定の置き場所に写す。
//
// 作業環境のプログラムは置き場所に書き込め、手元のファイルを指すリンクも作れる。リンクの先を消したり
// 書き換えたりしないように、書き込みは必ずrootを通す。途中のフォルダーがリンクなら、外して作り直す。
type homeSync struct {
	source string // 普段の設定の置き場所
	root   *os.Root
	// registered は、画面から登録したものの置き場所。普段の設定では上書きせず、消しもしない。
	registered map[string]bool
	// overridden は、画面から登録したものと名前が重なるため、写さないもの。
	overridden map[string]bool
}

// syncHome は、普段のClaude Codeの設定と、画面から登録したものを、作業環境の設定の置き場所に写す。
//
// 手元の設定をVMから書き換えられないように、見せるのではなく写す。スキルはシンボリックリンクで
// 管理されていることが多いので、リンク先の中身を写す。変わっていないファイルは写し直さない。
//
// keepMode なら、確認の仕方も写す。別のマシンに送るときに使う。
func syncHome(source, target string, keepMode bool, registered []Extension) error {
	if err := os.MkdirAll(target, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(target)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	s := &homeSync{source: source, root: root, registered: map[string]bool{}, overridden: map[string]bool{}}
	for _, e := range registered {
		s.registered[e.location()] = true
	}
	for _, c := range findCopied(source) {
		if overriding(registered, c) != nil {
			s.overridden[c.location] = true
		}
	}
	var errs []error
	if _, err := os.Stat(source); source != "" && err == nil {
		errs = append(errs, s.copyHome(keepMode))
	} else if source == "" || errors.Is(err, fs.ErrNotExist) {
		for _, folder := range extensionFolders {
			errs = append(errs, s.prune(folder, nil))
		}
	} else {
		errs = append(errs, err)
	}
	for _, e := range registered {
		if err := s.place(e); err != nil {
			errs = append(errs, fmt.Errorf("place %s: %w", e.location(), err))
		}
	}
	return errors.Join(errs...)
}

func (s *homeSync) copyHome(keepMode bool) error {
	if err := s.mkdir("plugins"); err != nil {
		return err
	}
	var errs []error
	for _, item := range homeRemoved {
		errs = append(errs, s.root.RemoveAll(item))
	}
	for _, item := range homeItems {
		errs = append(errs, s.mirror(filepath.Join(s.source, filepath.FromSlash(item)), item, nil))
	}
	errs = append(errs, s.syncMarketplaces(), s.syncSettings(keepMode), s.relocatePlugins())
	return errors.Join(errs...)
}

// mkdir はフォルダーを用意する。途中にフォルダーではないものがあれば、外して作り直す。
func (s *homeSync) mkdir(name string) error {
	if name == "." {
		return nil
	}
	if err := s.mkdir(path.Dir(name)); err != nil {
		return err
	}
	info, err := s.root.Lstat(name)
	if err == nil && info.IsDir() {
		return nil
	}
	if err == nil {
		err = s.root.Remove(name)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := s.root.Mkdir(name, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

func (s *homeSync) readDir(name string) ([]fs.DirEntry, error) {
	info, err := s.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir() {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return fs.ReadDir(s.root.FS(), name)
}

// prune は、フォルダーの中から、残すもの以外を消す。画面から登録したものは、いつも残す。
func (s *homeSync) prune(folder string, kept []string) error {
	if info, err := s.root.Lstat(folder); err == nil && !info.IsDir() {
		return s.root.Remove(folder)
	}
	entries, err := s.readDir(folder)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		name := path.Join(folder, e.Name())
		if !slices.Contains(kept, e.Name()) && !s.registered[name] {
			errs = append(errs, s.root.RemoveAll(name))
		}
	}
	return errors.Join(errs...)
}

// write はファイルを不可分に置き換える。同じ名前のリンクがあれば、先をたどらずに置き換える。
func (s *homeSync) write(name string, r io.Reader, mode fs.FileMode, modTime time.Time) error {
	if err := s.mkdir(path.Dir(name)); err != nil {
		return err
	}
	tmp := path.Join(path.Dir(name), ".tmp-"+rand.Text())
	f, err := s.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer func() { _ = s.root.Remove(tmp) }() // rename成功後は対象がなく何も起きない
	_, err = io.Copy(f, r)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if !modTime.IsZero() {
		if err := s.root.Chtimes(tmp, modTime, modTime); err != nil {
			return err
		}
	}
	if info, err := s.root.Lstat(name); err == nil && info.IsDir() {
		if err := s.root.RemoveAll(name); err != nil {
			return err
		}
	}
	return s.root.Rename(tmp, name)
}

// syncMarketplaces は、プラグインのカタログの目次だけを写す。目次がないと、プラグインが読み込まれない。
func (s *homeSync) syncMarketplaces() error {
	const dir, index = "plugins/marketplaces", ".claude-plugin"
	entries, err := os.ReadDir(filepath.Join(s.source, filepath.FromSlash(dir)))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := s.mkdir(dir); err != nil {
		return err
	}
	var kept []string
	var errs []error
	for _, e := range entries {
		from := filepath.Join(s.source, filepath.FromSlash(dir), e.Name(), index)
		if _, err := os.Stat(from); err != nil {
			continue
		}
		kept = append(kept, e.Name())
		catalog := path.Join(dir, e.Name())
		errs = append(errs, s.mkdir(catalog), s.prune(catalog, []string{index}), s.mirror(from, path.Join(catalog, index), nil))
	}
	return errors.Join(append(errs, s.prune(dir, kept))...)
}

// mirror は source を target に写し、source にないものを target から消す。
func (s *homeSync) mirror(source, target string, parents []string) error {
	info, err := os.Stat(source) // リンク先を見る
	if errors.Is(err, fs.ErrNotExist) {
		if slices.Contains(extensionFolders, target) {
			return s.prune(target, nil)
		}
		return s.root.RemoveAll(target)
	}
	if err != nil {
		return err
	}
	if info.Mode().IsRegular() {
		return s.mirrorFile(source, target, info)
	}
	if !info.IsDir() {
		return nil
	}
	real, err := filepath.EvalSymlinks(source)
	if err != nil {
		return err
	}
	if slices.Contains(parents, real) {
		return nil // 自分を含むフォルダーへのリンク
	}
	entries, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	if err := s.mkdir(target); err != nil {
		return err
	}
	var kept []string
	var errs []error
	for _, e := range entries {
		name := path.Join(target, e.Name())
		if slices.Contains(homeIgnored, e.Name()) || isSecretFile(e.Name()) || s.overridden[name] || s.registered[name] {
			continue
		}
		kept = append(kept, e.Name())
		errs = append(errs, s.mirror(filepath.Join(source, e.Name()), name, append(parents, real)))
	}
	return errors.Join(append(errs, s.prune(target, kept))...)
}

var (
	secretNames    = []string{".env", ".netrc", ".npmrc", ".pypirc", "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519"}
	secretSuffixes = []string{".pem", ".key", ".p12", ".pfx"}
)

// isSecretFile は、秘密を入れることの多い名前かを返す。
func isSecretFile(name string) bool {
	lower := strings.ToLower(name)
	return slices.Contains(secretNames, lower) || slices.Contains(secretSuffixes, filepath.Ext(lower)) ||
		strings.HasPrefix(lower, ".env.") && !strings.HasSuffix(lower, ".example") || strings.Contains(lower, "credentials")
}

func (s *homeSync) mirrorFile(source, target string, info fs.FileInfo) error {
	if info.Size() > maxHomeFile {
		slog.Warn("skip a large file in the claude settings", "path", source, "size", info.Size())
		return nil
	}
	if existing, err := s.root.Lstat(target); err == nil &&
		existing.Mode().IsRegular() && existing.Size() == info.Size() && existing.ModTime().Equal(info.ModTime()) {
		return nil
	}
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	return s.write(target, src, info.Mode().Perm()|0o600, info.ModTime())
}

func (s *homeSync) syncSettings(keepMode bool) error {
	const name = "settings.json"
	data, err := os.ReadFile(filepath.Join(s.source, name))
	if errors.Is(err, fs.ErrNotExist) {
		return s.root.RemoveAll(name)
	}
	if err != nil {
		return err
	}
	var all, kept = map[string]json.RawMessage{}, map[string]any{}
	if err := json.Unmarshal(data, &all); err != nil {
		slog.Warn("skip unreadable claude settings", "error", err)
		return nil
	}
	// プラグインのフックも動かさない。VMのCPUでは、起動のたびに数秒かかる。
	kept["disableAllHooks"] = true
	for _, key := range homeSettings {
		if value, ok := all[key]; ok {
			kept[key] = value
		}
	}
	if raw, ok := all["permissions"]; ok {
		var permissions map[string]json.RawMessage
		if json.Unmarshal(raw, &permissions) == nil {
			if !keepMode {
				delete(permissions, "defaultMode") // このアプリの設定で決める
			}
			delete(permissions, "additionalDirectories")
			kept["permissions"] = permissions
		}
	}
	data, err = json.MarshalIndent(kept, "", "  ")
	if err != nil {
		return err
	}
	return s.write(name, bytes.NewReader(data), 0o600, time.Time{})
}

// relocatePlugins は、プラグインの一覧を、書かれたホストのパスをVMの中のパスに書き換えて写す。
func (s *homeSync) relocatePlugins() error {
	from, err := json.Marshal(s.source)
	if err != nil {
		return err
	}
	for _, file := range []string{"installed_plugins.json", "known_marketplaces.json"} {
		target := path.Join("plugins", file)
		data, err := os.ReadFile(filepath.Join(s.source, "plugins", file))
		if errors.Is(err, fs.ErrNotExist) {
			if err := s.root.RemoveAll(target); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		moved := strings.ReplaceAll(string(data), strings.Trim(string(from), `"`), guestConfigDir)
		if err := s.write(target, strings.NewReader(moved), 0o600, time.Time{}); err != nil {
			return err
		}
	}
	return nil
}

// pluginHosts は、有効なプラグインのMCPサーバーの接続先を返す。
// 利用者が選んで入れたものなので、作業のたびに許可を尋ねない。
func pluginHosts(configDir string) []string {
	var settings struct {
		EnabledPlugins map[string]bool `json:"enabledPlugins"`
	}
	var installed struct {
		Plugins map[string][]struct {
			InstallPath string `json:"installPath"`
		} `json:"plugins"`
	}
	if readJSON(filepath.Join(configDir, "settings.json"), &settings) != nil ||
		readJSON(filepath.Join(configDir, "plugins", "installed_plugins.json"), &installed) != nil {
		return nil
	}
	var hosts []string
	for name, installs := range installed.Plugins {
		if !settings.EnabledPlugins[name] {
			continue
		}
		for _, install := range installs {
			relative, ok := strings.CutPrefix(install.InstallPath, guestConfigDir+"/")
			if !ok || !filepath.IsLocal(relative) {
				continue
			}
			var servers map[string]json.RawMessage
			if readJSON(filepath.Join(configDir, relative, ".mcp.json"), &servers) != nil {
				continue
			}
			var nested map[string]json.RawMessage
			if raw, ok := servers["mcpServers"]; ok && json.Unmarshal(raw, &nested) == nil {
				servers = nested
			}
			for _, raw := range servers {
				var server struct {
					URL string `json:"url"`
				}
				if json.Unmarshal(raw, &server) != nil {
					continue
				}
				if u, err := url.Parse(server.URL); err == nil && u.Hostname() != "" {
					hosts = append(hosts, strings.ToLower(u.Hostname()))
				}
			}
		}
	}
	return hosts
}

func readJSON(file string, v any) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("decode %s: %w", filepath.Base(file), err)
	}
	return nil
}
