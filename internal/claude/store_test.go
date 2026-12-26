package claude

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/goccy/go-linux/oci"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/session"
	"github.com/o-ga09/go-llama-chat/internal/storage"
)

func TestSettings(t *testing.T) {
	tests := []struct {
		name, user string
		want       Mode
	}{
		{"正常系: autoを引き継ぐ", `{"permissions":{"defaultMode":"auto"}}`, ModeAuto},
		{"正常系: bypassPermissionsを引き継ぐ", `{"permissions":{"defaultMode":"bypassPermissions"}}`, ModeBypass},
		{"正常系: このアプリにない種類は確認する", `{"permissions":{"defaultMode":"plan"}}`, ModeManual},
		{"正常系: 指定がなければ確認する", `{}`, ModeManual},
		{"異常系: 読めない設定なら確認する", `{`, ModeManual},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vault, user := t.TempDir(), filepath.Join(t.TempDir(), "settings.json")
			require.NoError(t, os.WriteFile(user, []byte(tt.user), 0o600))

			got, err := newSettingsStore(storage.NewDir(vault), user).Get()

			require.NoError(t, err)
			assert.Equal(t, Settings{Mode: tt.want, Suggest: true, AllowedHosts: []string{}}, got)
		})
	}

	t.Run("正常系: 選んだ後は、Claude Codeの設定より優先する", func(t *testing.T) {
		vault, user := t.TempDir(), filepath.Join(t.TempDir(), "settings.json")
		require.NoError(t, os.WriteFile(user, []byte(`{"permissions":{"defaultMode":"auto"}}`), 0o600))
		_, err := newSettingsStore(storage.NewDir(vault), user).Update(func(s *Settings) { s.Mode, s.Suggest = ModeManual, false })
		require.NoError(t, err)
		got, err := newSettingsStore(storage.NewDir(vault), user).Get()
		require.NoError(t, err)
		assert.Equal(t, Settings{Mode: ModeManual, AllowedHosts: []string{}}, got)
	})

	t.Run("異常系: 知らない値は保存しない", func(t *testing.T) {
		store := newSettingsStore(storage.NewDir(t.TempDir()), "")
		for _, edit := range []func(*Settings){
			func(s *Settings) { s.Mode = "yolo" },
			func(s *Settings) { s.Model = "--dangerously" },
		} {
			_, err := store.Update(edit)
			require.ErrorIs(t, err, ErrInvalidSettings)
		}
	})
}

func TestLog(t *testing.T) {
	vault := t.TempDir()
	log := newLog(storage.NewDir(vault))
	entries, err := log.List()
	require.NoError(t, err)
	assert.Empty(t, entries)

	base := time.Date(2026, 12, 26, 15, 0, 0, 0, time.UTC)
	require.NoError(t, log.Append(LogEntry{ID: "a", StartedAt: base, Status: session.DelegationRunning}))
	require.NoError(t, log.Append(LogEntry{ID: "b", StartedAt: base.Add(time.Minute), Status: session.DelegationRunning}))
	f, err := os.OpenFile(filepath.Join(vault, logName), os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString("{broken\n")
	require.NoError(t, errors.Join(err, f.Close()))
	require.NoError(t, log.Append(LogEntry{ID: "a", StartedAt: base, Status: session.DelegationDone, DurationMS: 5}))

	entries, err = newLog(storage.NewDir(vault)).List()
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, "b", entries[0].ID, "新しい順に並ぶこと")
	assert.Equal(t, session.DelegationDone, entries[1].Status, "後から書いた行を優先すること")
}

type fakeQuestioner struct {
	yes   bool
	asked int
}

func (q *fakeQuestioner) AskYesNo(context.Context, string) (bool, error) {
	q.asked++
	return q.yes, nil
}

func TestJudge(t *testing.T) {
	attachment := []session.Attachment{{Name: "a.csv"}}
	tests := []struct {
		name    string
		message session.Message
		yes     bool
		asked   int
		want    string
	}{
		{"正常系: 添付があれば、モデルに尋ねずに任せる", session.Message{Attachments: attachment}, false, 0, reasonAttachments},
		{"正常系: 作業の依頼で、モデルも必要と答えた", session.Message{Content: "素数を求めてファイルに保存して"}, true, 1, reasonWork},
		{"正常系: 作業らしいが、モデルは不要と答えた", session.Message{Content: "素数を求めてファイルに保存して"}, false, 1, ""},
		{"正常系: ただの会話は、モデルに尋ねない", session.Message{Content: "こんにちは"}, true, 0, ""},
		{"正常系: 作業の言葉を含む質問は、モデルに尋ねない", session.Message{Content: "ファイルとフォルダーの違いは？"}, true, 0, ""},
		{"正常系: 最新の情報を求める質問は尋ねる", session.Message{Content: "最新のGoのバージョンを教えて"}, true, 1, reasonWork},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			q := &fakeQuestioner{yes: tt.yes}
			got, err := Judge(t.Context(), q, tt.message)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.asked, q.asked)
		})
	}
}

func TestWorkspaces_Save(t *testing.T) {
	vault := t.TempDir()
	w, err := newWorkspaces(storage.NewDir(vault))
	require.NoError(t, err)
	_, _, err = w.prepare(sessionID, []Input{input("../report.md", "1"), input("report.md", "2"), input("report.md", "3")})
	require.NoError(t, err)

	saved, err := w.Save(t.Context(), sessionID, "売上: 2026/12…", session.DelegationFile{Path: "report.md"})
	require.NoError(t, err)
	assert.Equal(t, "Claude/売上 202612/report.md", saved)
	again, err := w.Save(t.Context(), sessionID, "売上: 2026/12…", session.DelegationFile{Path: "report 2.md"})
	require.NoError(t, err)
	assert.Equal(t, "Claude/売上 202612/report 2.md", again)
	third, err := w.Save(t.Context(), sessionID, "売上: 2026/12…", session.DelegationFile{Path: "report.md"})
	require.NoError(t, err)
	assert.Equal(t, "Claude/売上 202612/report 3.md", third, "保存済みのファイルを上書きしないこと")
	content, err := os.ReadFile(filepath.Join(vault, saved))
	require.NoError(t, err)
	assert.Equal(t, "2", string(content))

	assert.True(t, w.Exists(sessionID))
	require.NoError(t, w.close())
	assert.False(t, w.Exists(sessionID))
}

func TestWorkspaces_DoesNotFollowLinksOutside(t *testing.T) {
	vault := t.TempDir()
	secret := filepath.Join(t.TempDir(), "secret.txt")
	require.NoError(t, os.WriteFile(secret, []byte("secret"), 0o600))
	w, err := newWorkspaces(storage.NewDir(vault))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, w.close()) })
	dir, before, err := w.prepare(sessionID, nil)
	require.NoError(t, err)
	// VMの中のプログラムが作ったリンクを想定する。
	require.NoError(t, os.Symlink(secret, filepath.Join(dir, "link.txt")))
	require.NoError(t, os.Symlink(filepath.Dir(secret), filepath.Join(dir, "dir")))

	files, err := w.changes(sessionID, before)
	require.NoError(t, err)
	assert.Empty(t, files)
	for _, name := range []string{"link.txt", "dir/secret.txt", "../secret.txt", secret, "missing"} {
		_, err := w.Open(sessionID, name)
		require.ErrorIs(t, err, ErrFileNotFound, name)
		_, err = w.Save(t.Context(), sessionID, "x", session.DelegationFile{Path: name})
		require.ErrorIs(t, err, ErrFileNotFound, name)
	}
	_, err = w.Open("../"+sessionID, "x")
	require.ErrorIs(t, err, ErrFileNotFound)
}

func TestGate_Proxy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "hello from %s", r.Host)
	}))
	t.Cleanup(upstream.Close)
	answer := make(chan bool)
	g := newGate(t.Context(), Settings{Mode: ModeManual})
	ask := func(context.Context, HostGroup) bool { return <-answer }
	g.begin(t.Context(), Settings{Mode: ModeManual}, ask)
	g.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
	}
	proxy := httptest.NewServer(g)
	t.Cleanup(proxy.Close)
	proxyURL, err := url.Parse(proxy.URL)
	require.NoError(t, err)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}

	go func() { answer <- true }()
	res, err := client.Get("http://example.com/")
	require.NoError(t, err)
	body, err := io.ReadAll(res.Body)
	require.NoError(t, errors.Join(err, res.Body.Close()))
	assert.Equal(t, "hello from example.com", string(body))

	// HTTPSで使われるCONNECT
	conn, err := net.Dial("tcp", proxyURL.Host)
	require.NoError(t, err)
	_, err = conn.Write([]byte("CONNECT example.com:443 HTTP/1.1\r\nHost: example.com:443\r\n\r\nGET / HTTP/1.0\r\nHost: tunnel\r\n\r\n"))
	require.NoError(t, err)
	body, err = io.ReadAll(conn)
	require.NoError(t, errors.Join(err, conn.Close()))
	assert.Contains(t, string(body), "200 Connection Established")
	assert.Contains(t, string(body), "hello from tunnel")

	go func() { answer <- false }()
	res, err = client.Get("http://denied.example/")
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	assert.Equal(t, http.StatusForbidden, res.StatusCode)
	assert.Equal(t, []string{"example.com"}, g.end())

	res, err = client.Get("http://denied.example/")
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	assert.Equal(t, http.StatusForbidden, res.StatusCode, "作業していない間は、尋ねずに断ること")

	g.begin(t.Context(), Settings{Mode: ModeManual}, ask)
	res, err = client.Get("http://example.com/")
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	assert.Equal(t, http.StatusOK, res.StatusCode, "前の作業で許可した相手は、尋ね直さないこと")
	go func() { answer <- true }()
	res, err = client.Get("http://denied.example/")
	require.NoError(t, err)
	require.NoError(t, res.Body.Close())
	assert.Equal(t, http.StatusOK, res.StatusCode, "断った相手は、次の作業で尋ね直すこと")
}

func TestPublicDialer_RejectsPrivateAddresses(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	_, err := publicDialer.DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	require.ErrorIs(t, err, errPrivateAddress)
}

// tarOf は名前と中身の組からtarを作る。
func tarOf(t *testing.T, files ...[2]string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, f := range files {
		require.NoError(t, w.WriteHeader(&tar.Header{Name: f[0], Mode: 0o755, Size: int64(len(f[1]))}))
		_, err := w.Write([]byte(f[1]))
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	return b.Bytes()
}

// convertTinyImage は、ファイル1つだけのイメージをgo-linuxの形式で書き出す。
func convertTinyImage(t *testing.T) func(context.Context, io.Writer) error {
	t.Helper()
	layer := tarOf(t, [2]string{"hello.txt", "hello"})
	config, err := json.Marshal(map[string]any{
		"architecture": "arm64", "os": "linux",
		"rootfs": map[string]any{"type": "layers", "diff_ids": []string{fmt.Sprintf("sha256:%x", sha256.Sum256(layer))}},
	})
	require.NoError(t, err)
	archive := filepath.Join(t.TempDir(), "image.tar")
	require.NoError(t, os.WriteFile(archive, tarOf(t,
		[2]string{"config.json", string(config)}, [2]string{"layer.tar", string(layer)},
		[2]string{"manifest.json", `[{"Config":"config.json","RepoTags":["tiny:latest"],"Layers":["layer.tar"]}]`},
	), 0o600))
	cache := t.TempDir()
	return func(_ context.Context, w io.Writer) error {
		image, err := oci.Load(archive, oci.Options{CacheDir: cache})
		if err != nil {
			return err
		}
		_, err = image.WriteTo(w)
		return errors.Join(err, image.Close())
	}
}

func TestEnvironment_Prepare(t *testing.T) {
	var packed bytes.Buffer
	gz := gzip.NewWriter(&packed)
	_, err := gz.Write(tarOf(t, [2]string{"package/README.md", "x"}, [2]string{"package/claude", "binary"}, [2]string{"package/claude.exe", "binary"}, [2]string{"package/z", "after"}))
	require.NoError(t, errors.Join(err, gz.Close()))
	sum := sha512.Sum512(packed.Bytes())
	version, integrity := "2.0.0", "sha512-"+base64.StdEncoding.EncodeToString(sum[:])
	var requested []string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/claude.tgz" {
			_, _ = w.Write(packed.Bytes())
			return
		}
		requested = append(requested, r.URL.Path)
		_, _ = fmt.Fprintf(w, `{"version":%q,"dist":{"tarball":"%s/claude.tgz","integrity":%q}}`, version, srv.URL, integrity)
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	installed := ""
	open := func() *environment {
		e := newEnvironment(dir, "", installed, nil)
		e.registry, e.convert = srv.URL, convertTinyImage(t)
		t.Cleanup(func() { assert.NoError(t, e.close()) })
		return e
	}
	prepare := func(e *environment) EnvironmentStatus {
		e.prepare()
		require.Eventually(t, func() bool { return e.status().State != EnvironmentPreparing }, 10*time.Second, time.Millisecond)
		return e.status()
	}

	e := open()
	assert.Equal(t, EnvironmentStatus{State: EnvironmentEmpty}, e.status())
	_, _, err = e.files()
	require.ErrorIs(t, err, ErrNotReady)

	good := integrity
	integrity = "sha512-" + base64.StdEncoding.EncodeToString(make([]byte, 64))
	assert.Equal(t, EnvironmentStatus{State: EnvironmentEmpty, Failed: true}, prepare(e))
	assert.NoFileExists(t, filepath.Join(dir, "claude-code", version, "claude"), "改変された配布物を残さないこと")

	integrity = good
	assert.Equal(t, EnvironmentStatus{State: EnvironmentReady, Version: "2.0.0"}, prepare(e))
	image, claudePath, err := e.files()
	require.NoError(t, err)
	assert.NotNil(t, image)
	content, err := os.ReadFile(claudePath)
	require.NoError(t, err)
	assert.Equal(t, "binary", string(content))
	mode := func() os.FileMode {
		info, err := os.Stat(claudePath)
		require.NoError(t, err)
		return info.Mode().Perm()
	}
	assert.Equal(t, os.FileMode(0o700), mode(), "VMの中で実行できること")
	native, err := e.native()
	require.NoError(t, err)
	assert.Equal(t, "binary", readFile(t, native))
	if nativePackage() != claudePackage {
		assert.NotEqual(t, claudePath, native)
		assert.Equal(t, []string{"/" + claudePackage + "/latest", "/" + nativePackage() + "/2.0.0"}, requested[len(requested)-2:], "同じ版をそろえること")
	}

	// 実行権限を付けていなかった版でダウンロードした環境も、取り直さずに使えるようにする。
	require.NoError(t, os.Chmod(claudePath, 0o600))

	assert.Equal(t, EnvironmentReady, open().status().State, "次の起動では、ダウンロードせずに使えること")
	assert.Equal(t, os.FileMode(0o700), mode())

	requested, installed = nil, "/opt/bin/claude"
	withInstalled := open()
	assert.Equal(t, EnvironmentReady, prepare(withInstalled).State)
	assert.Equal(t, []string{"/" + claudePackage + "/latest"}, requested, "このパソコンに入っていれば、作業環境のものだけを取得すること")
	native, err = withInstalled.native()
	require.NoError(t, err)
	assert.Equal(t, installed, native)

	version = "bad/../version"
	assert.Equal(t, EnvironmentStatus{State: EnvironmentReady, Version: "2.0.0", Failed: true}, prepare(e), "更新に失敗しても、前の環境を使えること")
}
