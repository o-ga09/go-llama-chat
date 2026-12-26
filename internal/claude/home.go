package claude

import (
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
)

// maxHomeFile は、写すファイル1つの上限。スキルに付いてきた動画などを除く。
const maxHomeFile = 20 << 20

var (
	// homeItems は、普段のClaude Codeの設定のうち、作業環境でも使うもの。
	// 会話の履歴やログイン情報は含めない。
	// プラグインは、入れてあるものだけを写す。カタログの中身は大きく起動が遅くなるため、目次だけを写す（syncMarketplaces）。
	homeItems = []string{
		"CLAUDE.md", "skills", "agents", "commands", "output-styles",
		"plugins/cache", "plugins/installed_plugins.json", "plugins/known_marketplaces.json",
	}
	// homeRemoved は、以前の版が写していたもの。
	homeRemoved = []string{"plugins/synced", "plugins/store", "plugins/data"}
	// homeSettings は、settings.json のうち引き継ぐ項目。
	// hooks、statusLine、apiKeyHelper などホストのコマンドを動かす項目と、値に秘密を含みうるenvは引き継がない。
	homeSettings = []string{"permissions", "enabledPlugins", "extraKnownMarketplaces", "autoMode", "model", "modelSettings", "outputStyle", "language", "effortLevel"}
	// homeIgnored は写さないフォルダー。依存パッケージは、必要ならVMの中で入れ直せる。
	homeIgnored = []string{"node_modules", ".git", "__pycache__", ".venv"}
)

// syncHome は、普段のClaude Codeの設定を、作業環境の設定の置き場所に写す。
//
// 手元の設定をVMから書き換えられないように、見せるのではなく写す。スキルはシンボリックリンクで
// 管理されていることが多いので、リンク先の中身を写す。変わっていないファイルは写し直さない。
//
// keepMode なら、確認の仕方も写す。別のマシンに送るときに使う。
func syncHome(source, target string, keepMode bool) error {
	if source == "" {
		return nil
	}
	if _, err := os.Stat(source); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var errs []error
	if err := os.MkdirAll(filepath.Join(target, "plugins"), 0o700); err != nil {
		return err
	}
	for _, item := range homeRemoved {
		errs = append(errs, os.RemoveAll(filepath.Join(target, item)))
	}
	for _, item := range homeItems {
		errs = append(errs, mirror(filepath.Join(source, item), filepath.Join(target, item), nil))
	}
	errs = append(errs, syncMarketplaces(source, target), syncSettings(source, target, keepMode), relocatePlugins(source, target))
	return errors.Join(errs...)
}

// syncMarketplaces は、プラグインのカタログの目次だけを写す。目次がないと、プラグインが読み込まれない。
func syncMarketplaces(source, target string) error {
	const dir, index = "plugins/marketplaces", ".claude-plugin"
	entries, err := os.ReadDir(filepath.Join(source, dir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	kept := map[string]bool{}
	var errs []error
	for _, e := range entries {
		from := filepath.Join(source, dir, e.Name(), index)
		if _, err := os.Stat(from); err != nil {
			continue
		}
		kept[e.Name()] = true
		if err := os.MkdirAll(filepath.Join(target, dir, e.Name()), 0o700); err != nil {
			return err
		}
		old, err := os.ReadDir(filepath.Join(target, dir, e.Name()))
		if err != nil {
			return err
		}
		for _, o := range old {
			if o.Name() != index {
				errs = append(errs, os.RemoveAll(filepath.Join(target, dir, e.Name(), o.Name())))
			}
		}
		errs = append(errs, mirror(from, filepath.Join(target, dir, e.Name(), index), nil))
	}
	old, err := os.ReadDir(filepath.Join(target, dir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, o := range old {
		if !kept[o.Name()] {
			errs = append(errs, os.RemoveAll(filepath.Join(target, dir, o.Name())))
		}
	}
	return errors.Join(errs...)
}

// mirror は source を target に写し、source にないものを target から消す。
func mirror(source, target string, parents []string) error {
	info, err := os.Stat(source) // リンク先を見る
	if errors.Is(err, fs.ErrNotExist) {
		return os.RemoveAll(target)
	}
	if err != nil {
		return err
	}
	if info.Mode().IsRegular() {
		return mirrorFile(source, target, info)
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
	if existing, err := os.Lstat(target); err == nil && !existing.IsDir() {
		if err := os.Remove(target); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(target, 0o700); err != nil {
		return err
	}
	var kept []string
	var errs []error
	for _, e := range entries {
		if slices.Contains(homeIgnored, e.Name()) || isSecretFile(e.Name()) {
			continue
		}
		kept = append(kept, e.Name())
		errs = append(errs, mirror(filepath.Join(source, e.Name()), filepath.Join(target, e.Name()), append(parents, real)))
	}
	old, err := os.ReadDir(target)
	if err != nil {
		return err
	}
	for _, e := range old {
		if !slices.Contains(kept, e.Name()) {
			errs = append(errs, os.RemoveAll(filepath.Join(target, e.Name())))
		}
	}
	return errors.Join(errs...)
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

func mirrorFile(source, target string, info fs.FileInfo) error {
	if info.Size() > maxHomeFile {
		slog.Warn("skip a large file in the claude settings", "path", source, "size", info.Size())
		return nil
	}
	if existing, err := os.Lstat(target); err == nil {
		if existing.Mode().IsRegular() && existing.Size() == info.Size() && existing.ModTime().Equal(info.ModTime()) {
			return nil
		}
		if err := os.RemoveAll(target); err != nil {
			return err
		}
	}
	src, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm()|0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	if err := errors.Join(err, dst.Close()); err != nil {
		return err
	}
	return os.Chtimes(target, info.ModTime(), info.ModTime())
}

func syncSettings(source, target string, keepMode bool) error {
	data, err := os.ReadFile(filepath.Join(source, "settings.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return os.RemoveAll(filepath.Join(target, "settings.json"))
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
	return os.WriteFile(filepath.Join(target, "settings.json"), data, 0o600)
}

// relocatePlugins は、プラグインの一覧に書かれたホストのパスを、VMの中のパスに書き換える。
func relocatePlugins(source, target string) error {
	from, err := json.Marshal(source)
	if err != nil {
		return err
	}
	for _, name := range []string{"installed_plugins.json", "known_marketplaces.json"} {
		file := filepath.Join(target, "plugins", name)
		data, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		moved := strings.ReplaceAll(string(data), strings.Trim(string(from), `"`), guestConfigDir)
		if err := os.WriteFile(file, []byte(moved), 0o600); err != nil {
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
