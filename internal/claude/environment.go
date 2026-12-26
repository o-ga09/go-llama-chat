package claude

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"

	linux "github.com/goccy/go-linux"
	"github.com/goccy/go-linux/oci"

	"github.com/o-ga09/go-llama-chat/internal/atomicfile"
)

const (
	// baseImage は作業に使うLinux。git、curl、Pythonを含む。ほかの道具は tools で足す。
	baseImage = "buildpack-deps:bookworm-scm"
	// claudePackage は、npmが配布するClaude Codeの実行ファイル。go-linuxのCPUに合わせてarm64版を使う。
	claudePackage   = "@anthropic-ai/claude-code-linux-arm64"
	defaultRegistry = "https://registry.npmjs.org"
	manifestName    = "environment.json"
	imageName       = "linux.img"
)

var versionPattern = regexp.MustCompile(`^\d+\.\d+\.\d+[0-9A-Za-z.-]*$`)

// EnvironmentState は環境の準備の進み具合。
type EnvironmentState string

const (
	EnvironmentEmpty     EnvironmentState = "empty"
	EnvironmentPreparing EnvironmentState = "preparing"
	EnvironmentReady     EnvironmentState = "ready"
)

// EnvironmentStatus は画面に見せる環境の状況。
type EnvironmentStatus struct {
	State EnvironmentState `json:"state"`
	// Version は、ダウンロードしたClaude Codeの版。
	Version string `json:"version,omitempty"`
	// HostClaude は、すでに入っているClaude Codeを使うこと。ダウンロードするのはLinuxだけになる。
	HostClaude bool `json:"hostClaude,omitempty"`
	// LoadedBytes と TotalBytes は、ダウンロードの進み具合。Linuxの分は含まない。
	LoadedBytes int64 `json:"loadedBytes,omitempty"`
	TotalBytes  int64 `json:"totalBytes,omitempty"`
	// Failed は、直前の準備に失敗したこと。更新に失敗しても、前の環境は使い続けられる。
	Failed bool `json:"failed,omitempty"`
}

type manifest struct {
	// ClaudeVersion は、すでに入っているClaude Codeを使うなら空。
	ClaudeVersion string `json:"claudeVersion"`
	Image         string `json:"image"`
	Tools         string `json:"tools"`
}

// environment はClaude CodeとLinuxのダウンロードと、VMが使うファイルを受け持つ。
type environment struct {
	dir        string
	hostClaude string
	// nativeClaude は、すでに入っている、このパソコンで動くClaude Code。空ならダウンロードする。
	nativeClaude string
	registry     string
	tools        []tool
	// convert はイメージを取得し、go-linuxが直接読める1つのファイルにして書き出す。
	convert func(ctx context.Context, w io.Writer) error

	cancel context.CancelFunc
	ctx    context.Context
	wg     sync.WaitGroup

	mu         sync.Mutex
	current    EnvironmentStatus
	image      linux.Image
	claudePath string
	nativePath string
	closers    []io.Closer // 更新前のイメージは作業中のVMが使っているため、最後にまとめて閉じる
}

func newEnvironment(dir, hostClaude, nativeClaude string, tools []tool) *environment {
	ctx, cancel := context.WithCancel(context.Background())
	e := &environment{
		dir: dir, hostClaude: hostClaude, nativeClaude: cmp.Or(nativeClaude, hostClaude), registry: defaultRegistry, tools: tools,
		ctx: ctx, cancel: cancel, current: EnvironmentStatus{State: EnvironmentEmpty},
	}
	e.convert = e.pullImage
	if err := e.load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("claude environment needs to be prepared again", "error", err)
	}
	return e
}

func (e *environment) close() error {
	e.cancel()
	e.wg.Wait()
	e.mu.Lock()
	defer e.mu.Unlock()
	var errs []error
	for _, c := range e.closers {
		errs = append(errs, c.Close())
	}
	e.closers = nil
	return errors.Join(errs...)
}

func (e *environment) status() EnvironmentStatus {
	e.mu.Lock()
	defer e.mu.Unlock()
	status := e.current
	status.HostClaude = e.hostClaude != ""
	return status
}

// files はVMに渡すイメージと、Claude Codeの実行ファイルを返す。
func (e *environment) files() (linux.Image, string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.claudePath == "" {
		return nil, "", ErrNotReady
	}
	return e.image, e.claudePath, nil
}

// native は、作業環境の外で動くClaude Codeを返す。ログインとログアウトにだけ使う。
func (e *environment) native() (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.nativePath == "" {
		return "", ErrNotReady
	}
	return e.nativePath, nil
}

// load は前回までに準備した環境を開く。
func (e *environment) load() error {
	data, err := os.ReadFile(filepath.Join(e.dir, manifestName))
	if err != nil {
		return err
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("decode %s: %w", manifestName, err)
	}
	if m.Image != baseImage || m.Tools != toolsID(e.tools) {
		return errors.New("environment is outdated")
	}
	claudePath := e.hostClaude
	if claudePath == "" {
		if !versionPattern.MatchString(m.ClaudeVersion) {
			return errors.New("claude code has not been downloaded")
		}
		claudePath = e.claudePathOf(m.ClaudeVersion)
		// ダウンロードしたファイルには実行権限がなく、そのままではVMの中で起動できない。
		if err := os.Chmod(claudePath, 0o700); err != nil {
			return err
		}
	}
	nativePath := e.nativeClaude
	if nativePath == "" {
		nativePath = e.nativePathOf(m.ClaudeVersion)
		if err := os.Chmod(nativePath, 0o700); err != nil {
			return err
		}
	}
	f, err := os.Open(filepath.Join(e.dir, imageName))
	if err != nil {
		return err
	}
	// go-linuxの版が変わって読めなくなったイメージは、ここで分かる。
	image, err := oci.Read(f)
	if err != nil {
		return errors.Join(fmt.Errorf("read linux image: %w", err), f.Close())
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.image, e.claudePath, e.nativePath = image, claudePath, nativePath
	e.closers = append(e.closers, image, f)
	e.current = EnvironmentStatus{State: EnvironmentReady, Version: m.ClaudeVersion}
	return nil
}

func (e *environment) claudePathOf(version string) string {
	return filepath.Join(e.dir, "claude-code", version, "claude")
}

// nativePathOf は、ダウンロードした、このパソコンで動くClaude Codeのパス。
func (e *environment) nativePathOf(version string) string {
	if nativePackage() == claudePackage {
		return e.claudePathOf(version)
	}
	return filepath.Join(e.dir, "claude-native", version, "claude")
}

// nativePackage は、このパソコンのOSとCPUに合うClaude Codeのパッケージ。
func nativePackage() string {
	platform := strings.NewReplacer("windows", "win32", "amd64", "x64").Replace(runtime.GOOS + "-" + runtime.GOARCH)
	return "@anthropic-ai/claude-code-" + platform
}

// prepare は最新のClaude CodeとLinuxのダウンロードを裏で始める。進行中なら何もしない。
func (e *environment) prepare() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.current.State == EnvironmentPreparing || e.ctx.Err() != nil {
		return
	}
	previous := e.current
	e.current = EnvironmentStatus{State: EnvironmentPreparing}
	e.wg.Go(func() {
		err := e.download(e.ctx)
		if err == nil {
			err = e.load()
		}
		if err == nil {
			return
		}
		slog.Error("prepare claude environment", "error", err)
		e.mu.Lock()
		defer e.mu.Unlock()
		e.current = previous
		e.current.Failed = true
	})
}

func (e *environment) download(ctx context.Context) error {
	if err := os.MkdirAll(e.dir, 0o700); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	image := make(chan error, 1)
	go func() {
		if e.hasImage() {
			image <- nil
			return
		}
		// 同じ名前に置き換えても、開いているVMは前のファイルを読み続けられる。
		r, w := io.Pipe()
		go func() { w.CloseWithError(e.convert(ctx, w)) }()
		err := atomicfile.WriteFrom(filepath.Join(e.dir, imageName), r)
		if err != nil {
			cancel()
		}
		image <- errors.Join(err, r.Close())
	}()
	var version string
	err := downloadTools(ctx, e.toolsDir(), e.tools, e.progress())
	if err != nil {
		cancel()
	} else if e.hostClaude == "" {
		if version, err = e.downloadClaude(ctx); err != nil {
			cancel()
		}
	}
	if err := errors.Join(err, <-image); err != nil {
		return err
	}
	data, err := json.Marshal(manifest{ClaudeVersion: version, Image: baseImage, Tools: toolsID(e.tools)})
	if err != nil {
		return err
	}
	return atomicfile.Write(filepath.Join(e.dir, manifestName), data)
}

func (e *environment) toolsDir() string { return filepath.Join(e.dir, "tools") }

// progress は、1つのファイルをダウンロードするたびに呼ばれる関数を返す。画面には合計を見せる。
func (e *environment) progress() func(loaded, total int64) {
	var lastLoaded, lastTotal int64
	return func(loaded, total int64) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if loaded < lastLoaded { // 次のファイルに移った
			lastLoaded, lastTotal = 0, 0
		}
		e.current.LoadedBytes += loaded - lastLoaded
		e.current.TotalBytes += total - lastTotal
		lastLoaded, lastTotal = loaded, total
	}
}

// hasImage は、いま使っているLinuxをそのまま使えるかを返す。Claude Codeだけを更新するときに、取り直さずに済む。
func (e *environment) hasImage() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.image != nil
}

func (e *environment) pullImage(ctx context.Context, w io.Writer) (err error) {
	// go-linuxのキャッシュには、書き出すファイルと同じ大きさの写しが残る。
	cache, err := os.MkdirTemp(e.dir, "pull-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(cache)) }()
	image, err := oci.Pull(ctx, baseImage, oci.Options{CacheDir: cache})
	if err != nil {
		return fmt.Errorf("pull %s: %w", baseImage, err)
	}
	_, err = image.WriteTo(w)
	return errors.Join(err, image.Close())
}

// downloadClaude は最新のClaude Codeを取得し、版を返す。作業環境の外で動くものがなければ、同じ版をそろえる。
func (e *environment) downloadClaude(ctx context.Context) (string, error) {
	version, err := e.downloadPackage(ctx, claudePackage, "latest", "package/claude", e.claudePathOf)
	if err != nil || e.nativeClaude != "" || nativePackage() == claudePackage {
		return version, err
	}
	binary := "package/claude"
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	return e.downloadPackage(ctx, nativePackage(), version, binary, e.nativePathOf)
}

// downloadPackage は、パッケージから実行ファイルを取り出し、版を返す。すでにあればダウンロードしない。
func (e *environment) downloadPackage(ctx context.Context, name, version, binary string, pathOf func(version string) string) (string, error) {
	res, err := get(ctx, e.registry+"/"+name+"/"+version)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	var latest struct {
		Version string `json:"version"`
		Dist    struct {
			Tarball   string `json:"tarball"`
			Integrity string `json:"integrity"`
		} `json:"dist"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&latest); err != nil {
		return "", fmt.Errorf("decode package metadata: %w", err)
	}
	if !versionPattern.MatchString(latest.Version) {
		return "", fmt.Errorf("unexpected version %q", latest.Version)
	}
	target := pathOf(latest.Version)
	if _, err := os.Stat(target); err == nil {
		return latest.Version, nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return "", err
	}
	return latest.Version, e.fetchBinary(ctx, latest.Dist.Tarball, latest.Dist.Integrity, binary, target)
}

// fetchBinary は配布物から実行ファイルを取り出す。ハッシュが合うまで target には置かない。
func (e *environment) fetchBinary(ctx context.Context, tarball, integrity, name, target string) error {
	want, ok := strings.CutPrefix(integrity, "sha512-")
	if !ok {
		return fmt.Errorf("unsupported integrity %q", integrity)
	}
	res, err := get(ctx, tarball)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()

	digest := sha512.New()
	report := e.progress()
	body := io.TeeReader(&progressReader{r: res.Body, report: func(loaded int64) { report(loaded, max(res.ContentLength, 0)) }}, digest)
	binary, err := findInTar(body, name)
	if err != nil {
		return err
	}
	return atomicfile.WriteFrom(target, &verifiedReader{binary: binary, rest: body, digest: digest, want: want})
}

// verifiedReader は実行ファイルを読ませ、最後に配布物全体のハッシュを確かめる。
// 合わなければエラーで終わるため、書き込み側はファイルを残さない。
type verifiedReader struct {
	binary, rest io.Reader
	digest       hash.Hash
	want         string
}

func (r *verifiedReader) Read(p []byte) (int, error) {
	n, err := r.binary.Read(p)
	if !errors.Is(err, io.EOF) {
		return n, err
	}
	if _, err := io.Copy(io.Discard, r.rest); err != nil {
		return n, err
	}
	if got := base64.StdEncoding.EncodeToString(r.digest.Sum(nil)); got != r.want {
		return n, errors.New("downloaded package does not match its integrity")
	}
	return n, io.EOF
}

func findInTar(r io.Reader, name string) (io.Reader, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("read package: %w", err)
	}
	archive := tar.NewReader(gz)
	for {
		header, err := archive.Next()
		if err != nil {
			return nil, fmt.Errorf("find %s in package: %w", name, err)
		}
		if header.Name == name && header.Typeflag == tar.TypeReg {
			return archive, nil
		}
	}
}

type progressReader struct {
	r      io.Reader
	loaded int64
	report func(loaded int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.loaded += int64(n)
	p.report(p.loaded)
	return n, err
}

func get(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, errors.Join(fmt.Errorf("GET %s: %s", url, res.Status), res.Body.Close())
	}
	return res, nil
}
