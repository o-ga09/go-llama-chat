package claude

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// elfOf は、動的リンカの指定だけを持つ最小の実行ファイルを作る。
func elfOf(t *testing.T, machine elf.Machine, interpreter string) []byte {
	t.Helper()
	const headers = 64 + 56
	header := elf.Header64{
		Type: uint16(elf.ET_EXEC), Machine: uint16(machine), Version: 1, Phoff: 64, Ehsize: 64, Phentsize: 56, Phnum: 1, Shentsize: 64,
	}
	copy(header.Ident[:], elf.ELFMAG)
	header.Ident[elf.EI_CLASS], header.Ident[elf.EI_DATA], header.Ident[elf.EI_VERSION] = byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), 1
	size := uint64(len(interpreter) + 1)
	var b bytes.Buffer
	require.NoError(t, binary.Write(&b, binary.LittleEndian, header))
	require.NoError(t, binary.Write(&b, binary.LittleEndian, elf.Prog64{Type: uint32(elf.PT_INTERP), Off: headers, Filesz: size, Memsz: size}))
	return append(append(b.Bytes(), interpreter...), 0)
}

func TestFindHostClaude(t *testing.T) {
	tests := []struct {
		name    string
		content []byte
		found   bool
	}{
		{"正常系: arm64のLinux版", elfOf(t, elf.EM_AARCH64, guestInterpreter), true},
		{"正常系: x86のLinux版は使えない", elfOf(t, elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2"), false},
		{"正常系: Alpine用は使えない", elfOf(t, elf.EM_AARCH64, "/lib/ld-musl-aarch64.so.1"), false},
		{"正常系: Mac版は使えない", []byte("\xcf\xfa\xed\xfe"), false},
		{"正常系: スクリプトは使えない", []byte("#!/bin/sh\n"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			require.NoError(t, err)
			// npmと同じく、PATHにはリンクだけがある。
			target := filepath.Join(dir, "claude.exe")
			require.NoError(t, os.WriteFile(target, tt.content, 0o700))
			bin := filepath.Join(dir, "bin")
			require.NoError(t, os.Mkdir(bin, 0o700))
			require.NoError(t, os.Symlink(target, filepath.Join(bin, "claude")))
			t.Setenv("PATH", bin)

			want := ""
			if tt.found {
				want = target
			}
			assert.Equal(t, want, findHostClaude())
		})
	}

	t.Run("正常系: 入っていない", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		assert.Empty(t, findHostClaude())
	})
}

func TestEnvironment_UsesHostClaude(t *testing.T) {
	dir := t.TempDir()
	host := filepath.Join(t.TempDir(), "claude.exe")
	require.NoError(t, os.WriteFile(host, []byte("x"), 0o755))
	e := newEnvironment(dir, host, "", nil)
	t.Cleanup(func() { assert.NoError(t, e.close()) })
	e.registry, e.convert = "http://127.0.0.1:0", convertTinyImage(t) // Claude Codeを取りに行けば失敗する
	assert.Equal(t, EnvironmentStatus{State: EnvironmentEmpty, HostClaude: true}, e.status())

	require.NoError(t, e.download(t.Context()))
	require.NoError(t, e.load())

	assert.Equal(t, EnvironmentStatus{State: EnvironmentReady, HostClaude: true}, e.status())
	_, path, err := e.files()
	require.NoError(t, err)
	assert.Equal(t, host, path)
	info, err := os.Stat(host)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm(), "入っているファイルには手を加えないこと")

	native, err := e.native()
	require.NoError(t, err)
	assert.Equal(t, host, native, "ログインにも、入っているものを使うこと")

	without := newEnvironment(dir, "", "", nil)
	t.Cleanup(func() { assert.NoError(t, without.close()) })
	assert.Equal(t, EnvironmentEmpty, without.status().State, "入っていたものがなくなれば、ダウンロードが要ること")
}
