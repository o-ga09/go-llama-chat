package claude

import (
	"debug/elf"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
)

// guestInterpreter は、作業に使うLinux（Debianのarm64版）にある動的リンカ。
const guestInterpreter = "/lib/ld-linux-aarch64.so.1"

// findHostClaude は、すでに入っているClaude Codeのうち、VMの中でも動くものを探す。なければ空を返す。
// npmやインストーラーで入れたLinuxのホストで見つかる。Mac版やWindows版は、VMの中では動かない。
func findHostClaude() string {
	path, err := exec.LookPath("claude")
	if err != nil {
		return ""
	}
	// PATHにあるのは多くの場合リンクで、VMにはその先のフォルダーを見せる。
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return ""
	}
	if path, err = filepath.Abs(path); err != nil || !runsInGuest(path) {
		return ""
	}
	return path
}

// runsInGuest は、VMのCPUとライブラリで動く実行ファイルかを返す。
func runsInGuest(path string) bool {
	f, err := elf.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	if f.Machine != elf.EM_AARCH64 {
		return false
	}
	for _, p := range f.Progs {
		if p.Type != elf.PT_INTERP {
			continue
		}
		interpreter, err := io.ReadAll(io.LimitReader(p.Open(), 256))
		return err == nil && strings.TrimRight(string(interpreter), "\x00") == guestInterpreter
	}
	return false
}
