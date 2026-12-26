package claude

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// guestToolsDir は、道具を置くVMの中の場所。読み取り専用で見せる。
const guestToolsDir = "/opt/tools"

// tool は、作業環境に最初から入れておく道具。
//
// 配布元が公開しているハッシュを確かめたうえで、版とハッシュを固定している。更新するときは両方を書き換えること。
type tool struct {
	name, version string
	url           string
	sha256        string
	// strip は、書庫の中で取り除く先頭のフォルダー。空なら、ファイルをそのまま置く。
	strip string
	// commands は、VMのPATHに置く名前と、それが指すファイル。
	commands map[string]string
}

var tools = []tool{
	{
		name: "go", version: "1.27.5", strip: "go/",
		url:      "https://go.dev/dl/go1.27.5.linux-arm64.tar.gz",
		sha256:   "6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb",
		commands: map[string]string{"go": "bin/go", "gofmt": "bin/gofmt"},
	},
	{
		name: "node", version: "24.24.0", strip: "node-v24.24.0-linux-arm64/",
		url:      "https://nodejs.org/dist/v24.24.0/node-v24.24.0-linux-arm64.tar.gz",
		sha256:   "b6f6681e3560e4d61ffbcd6686e25640624276f4b6b28015647bbeee0fb9a5a8",
		commands: map[string]string{"node": "bin/node", "npm": "bin/npm", "npx": "bin/npx"},
	},
	{
		name: "pnpm", version: "10.20.0", strip: "package/",
		url:      "https://registry.npmjs.org/pnpm/-/pnpm-10.20.0.tgz",
		sha256:   "47a3352808501b8d1ef20112273b6a5dcfa53d28a55bcce36d268e878bd6bfe9",
		commands: map[string]string{"pnpm": "bin/pnpm.cjs", "pnpx": "bin/pnpx.cjs"},
	},
	{
		name: "gh", version: "2.108.0", strip: "gh_2.108.0_linux_arm64/",
		url:      "https://github.com/cli/cli/releases/download/v2.108.0/gh_2.108.0_linux_arm64.tar.gz",
		sha256:   "46bb1b078dc84ce817b6a14dc1eeb3e1d7c7e6c16f61a84b73ed8a2f4466df02",
		commands: map[string]string{"gh": "bin/gh"},
	},
	{
		name: "jq", version: "1.8.2",
		url:      "https://github.com/jqlang/jq/releases/download/jq-1.8.2/jq-linux-arm64",
		sha256:   "8b85c817833814ddca00a144c33705546355afccf0cf39b188f3cdb48b852309",
		commands: map[string]string{"jq": "jq"},
	},
	{
		name: "pip", version: "26.3.1",
		url:    "https://files.pythonhosted.org/packages/81/58/267b69da183283de67d6f1567dca30b7725f556a5a96451a096e426097e4/pip-26.3.1-py3-none-any.whl",
		sha256: "5a08f47025d7d2502ca1434017098ba9ad26ab253cbfde8065aa4accc0d22afb",
	},
}

func (t tool) dir() string { return t.name + "-" + t.version }

// toolsID は、道具の組み合わせを表す。変わったら、準備をやり直す。
func toolsID(tools []tool) string {
	h := sha256.New()
	for _, t := range tools {
		_, _ = io.WriteString(h, t.name+t.version+t.sha256+"\n")
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// downloadTools は、まだない道具を dir に取得する。
func downloadTools(ctx context.Context, dir string, tools []tool, report func(loaded, total int64)) error {
	for _, t := range tools {
		target := filepath.Join(dir, t.dir())
		if _, err := os.Stat(target); err == nil {
			continue
		}
		if err := t.download(ctx, dir, target, report); err != nil {
			return fmt.Errorf("download %s: %w", t.name, err)
		}
	}
	return nil
}

func (t tool) download(ctx context.Context, dir, target string, report func(loaded, total int64)) (err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// ハッシュを確かめ終わるまで、別の名前で展開しておく。
	tmp, err := os.MkdirTemp(dir, ".tmp-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()
	root, err := os.OpenRoot(tmp)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	res, err := get(ctx, t.url)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	digest := sha256.New()
	body := io.TeeReader(&progressReader{r: res.Body, report: func(loaded int64) { report(loaded, max(res.ContentLength, 0)) }}, digest)
	if t.strip == "" {
		err = writeTo(root, path.Base(t.fileName()), body, 0o755)
	} else {
		err = extract(root, body, t.strip)
	}
	if err != nil {
		return err
	}
	if _, err := io.Copy(io.Discard, body); err != nil {
		return err
	}
	if got := hex.EncodeToString(digest.Sum(nil)); got != t.sha256 {
		return fmt.Errorf("unexpected sha256 %s", got)
	}
	return os.Rename(tmp, target)
}

// fileName は、書庫ではない道具を保存する名前。
func (t tool) fileName() string {
	for _, file := range t.commands {
		return file
	}
	return path.Base(t.url)
}

func extract(root *os.Root, r io.Reader, strip string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	archive := tar.NewReader(gz)
	for {
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name, ok := strings.CutPrefix(path.Clean(header.Name), strings.TrimSuffix(strip, "/"))
		if name = strings.TrimPrefix(name, "/"); !ok || name == "" {
			continue
		}
		switch header.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o755)
		case tar.TypeReg:
			err = writeTo(root, name, archive, os.FileMode(header.Mode)&0o755|0o600)
		case tar.TypeSymlink:
			if err = root.MkdirAll(path.Dir(name), 0o755); err == nil {
				err = root.Symlink(header.Linkname, name)
			}
		}
		if err != nil {
			return err
		}
	}
}

func writeTo(root *os.Root, name string, r io.Reader, mode os.FileMode) error {
	if err := root.MkdirAll(path.Dir(name), 0o755); err != nil {
		return err
	}
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	return errors.Join(err, f.Close())
}

// setupScript は、VMの起動直後に、道具をPATHに置いてgitを使えるようにするシェルスクリプトを作る。
func setupScript(tools []tool) string {
	var b strings.Builder
	b.WriteString("set -e\nmkdir -p /usr/local/bin\n")
	for _, t := range tools {
		for command, file := range t.commands {
			fmt.Fprintf(&b, "ln -sf %s/%s/%s /usr/local/bin/%s\n", guestToolsDir, t.dir(), file, command)
		}
		if t.name == "pip" {
			wheel := path.Join(guestToolsDir, t.dir(), path.Base(t.url))
			fmt.Fprintf(&b, "printf '#!/bin/sh\\nexec python3 %s/pip \"$@\"\\n' > /usr/local/bin/pip\nchmod 755 /usr/local/bin/pip\ncp /usr/local/bin/pip /usr/local/bin/pip3\n", wheel)
		}
	}
	return b.String()
}
