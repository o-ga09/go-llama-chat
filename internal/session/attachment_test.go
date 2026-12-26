package session_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

func TestNewAttachment(t *testing.T) {
	tests := []struct {
		name          string
		fileName      string
		mediaType     string
		wantName      string
		wantMediaType string
	}{
		{"正常系: そのまま使える値", "猫.png", "image/png", "猫.png", "image/png"},
		{"正常系: 種類のパラメータは除き、小文字にする", "a.txt", "Text/Plain; charset=utf-8", "a.txt", "text/plain"},
		{"正常系: 種類が不明なら汎用の種類にする", "a.bin", "", "a.bin", "application/octet-stream"},
		{"正常系: 種類の形式が不正なら汎用の種類にする", "a.bin", "png\r\nX-Evil: 1", "a.bin", "application/octet-stream"},
		{"正常系: 名前の制御文字を除く", "a\n## 偽の見出し\x00.png", "image/png", "a## 偽の見出し.png", "image/png"},
		{"正常系: 名前がなければ補う", " \n", "image/png", "file", "image/png"},
		{"正常系: 長い名前は切り詰める", strings.Repeat("あ", 300), "image/png", strings.Repeat("あ", 255), "image/png"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := session.NewAttachment("id", tt.fileName, tt.mediaType)
			assert.Equal(t, session.Attachment{ID: "id", Name: tt.wantName, MediaType: tt.wantMediaType}, got)
		})
	}
}

func TestVaultAttachmentStore_SaveAndOpen(t *testing.T) {
	const sessionID = "20261226-120000-0123abcd"
	tests := []struct {
		name     string
		fileName string
		wantID   string
	}{
		{"正常系: 拡張子を小文字にして残す", "写真.PNG", `^[0-9a-f]{16}\.png$`},
		{"正常系: 拡張子がない", "README", `^[0-9a-f]{16}$`},
		{"正常系: パスに使えない拡張子は捨てる", "a./../../evil", `^[0-9a-f]{16}$`},
		{"正常系: 長すぎる拡張子は捨てる", "a." + strings.Repeat("x", 20), `^[0-9a-f]{16}$`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vault := t.TempDir()
			store := session.NewVaultAttachmentStore(vault)

			id, err := store.Save(t.Context(), sessionID, tt.fileName, strings.NewReader("内容"))

			require.NoError(t, err)
			assert.Regexp(t, tt.wantID, id)
			assert.FileExists(t, filepath.Join(vault, "chats", "attachments", sessionID, id))

			f, err := store.Open(t.Context(), sessionID, id)
			require.NoError(t, err)
			defer func() { _ = f.Close() }()
			content, err := io.ReadAll(f)
			require.NoError(t, err)
			assert.Equal(t, "内容", string(content))
		})
	}
}

func TestVaultAttachmentStore_Save_Errors(t *testing.T) {
	t.Run("異常系: 途中で読み込みに失敗したら、書きかけのファイルを残さない", func(t *testing.T) {
		vault := t.TempDir()
		store := session.NewVaultAttachmentStore(vault)
		cause := errors.New("connection lost")

		_, err := store.Save(t.Context(), "20261226-120000-0123abcd", "a.png",
			io.MultiReader(strings.NewReader("途中"), iotest.ErrReader(cause)))

		require.ErrorIs(t, err, cause)
		entries, err := os.ReadDir(filepath.Join(vault, "chats", "attachments", "20261226-120000-0123abcd"))
		require.NoError(t, err)
		assert.Empty(t, entries)
	})

	t.Run("異常系: 不正な会話IDでは保存しない", func(t *testing.T) {
		_, err := session.NewVaultAttachmentStore(t.TempDir()).Save(t.Context(), "../x", "a.png", strings.NewReader("x"))
		assert.ErrorIs(t, err, session.ErrNotFound)
	})
}

func TestVaultAttachmentStore_Open_NotFound(t *testing.T) {
	const sessionID = "20261226-120000-0123abcd"
	vault := t.TempDir()
	store := session.NewVaultAttachmentStore(vault)
	id, err := store.Save(t.Context(), sessionID, "a.png", strings.NewReader("x"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(vault, "chats", "secret.json"), []byte("{}"), 0o600))

	tests := []struct{ name, sessionID, id string }{
		{"異常系: 存在しない添付", sessionID, "0123456789abcdef.png"},
		{"異常系: 別の会話の添付", "20261226-120000-ffffffff", id},
		{"異常系: 親ディレクトリをたどる", sessionID, "../../secret.json"},
		{"異常系: 会話IDで親ディレクトリをたどる", "..", id},
		{"異常系: 空のID", sessionID, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := store.Open(t.Context(), tt.sessionID, tt.id)
			assert.ErrorIs(t, err, session.ErrAttachmentNotFound)
		})
	}
}
