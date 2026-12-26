package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/o-ga09/go-llama-chat/internal/atomicfile"
)

// attachmentsDir は chatsDir の中に置く。会話のノートから相対パスで参照できる。
const attachmentsDir = "attachments"

var (
	// attachmentIDPattern は Save が発行するIDの形式。外部入力のIDをパスに使う前の検証を兼ねる。
	attachmentIDPattern = regexp.MustCompile(`^[0-9a-f]{16}(\.[a-z0-9]{1,10})?$`)
	extensionPattern    = regexp.MustCompile(`^\.[a-z0-9]{1,10}$`)
)

// VaultAttachmentStore はVault内の chats/attachments/<会話ID>/ に添付ファイルを保存する。
//
// IDをそのままファイル名にする。Obsidianが種類を判別できるよう、元の拡張子を残す。
type VaultAttachmentStore struct {
	dir string
}

var _ AttachmentStore = (*VaultAttachmentStore)(nil)

// NewVaultAttachmentStore はVaultルートを受け取る。保存先は最初の保存時に作る。
func NewVaultAttachmentStore(vault string) *VaultAttachmentStore {
	return &VaultAttachmentStore{dir: filepath.Join(vault, chatsDir, attachmentsDir)}
}

func (s *VaultAttachmentStore) Save(_ context.Context, sessionID, name string, r io.Reader) (string, error) {
	if !idPattern.MatchString(sessionID) {
		return "", ErrNotFound
	}
	dir := filepath.Join(s.dir, sessionID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create attachments directory: %w", err)
	}
	id := newAttachmentID(name)
	if err := atomicfile.WriteFrom(filepath.Join(dir, id), r); err != nil {
		return "", err
	}
	return id, nil
}

// newAttachmentID は、元の拡張子を残したIDを発行する。
func newAttachmentID(name string) string {
	id := randomHex(8)
	if ext := strings.ToLower(filepath.Ext(name)); extensionPattern.MatchString(ext) {
		id += ext
	}
	return id
}

func (s *VaultAttachmentStore) Open(_ context.Context, sessionID, id string) (io.ReadSeekCloser, error) {
	if !idPattern.MatchString(sessionID) || !attachmentIDPattern.MatchString(id) {
		return nil, ErrAttachmentNotFound
	}
	f, err := os.Open(filepath.Join(s.dir, sessionID, id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrAttachmentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("open attachment %s: %w", id, err)
	}
	return f, nil
}
