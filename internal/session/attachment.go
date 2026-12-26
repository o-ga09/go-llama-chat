package session

import (
	"context"
	"errors"
	"io"
	"mime"
	"strings"
	"unicode"
)

// ErrAttachmentNotFound は指定した添付ファイルが存在しないことを表す。
var ErrAttachmentNotFound = errors.New("attachment not found")

const (
	defaultAttachmentName = "file"
	defaultMediaType      = "application/octet-stream"
	maxAttachmentNameLen  = 255
)

// Attachment は発言に添えられたファイル。中身は AttachmentStore が持つ。
type Attachment struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	MediaType string `json:"mediaType"`
}

// NewAttachment は利用者から受け取った名前と種類を、保存や表示に使える形に整える。
func NewAttachment(id, name, mediaType string) Attachment {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name))
	if runes := []rune(name); len(runes) > maxAttachmentNameLen {
		name = string(runes[:maxAttachmentNameLen])
	}
	if name == "" {
		name = defaultAttachmentName
	}
	parsed, _, err := mime.ParseMediaType(mediaType)
	if err != nil {
		parsed = defaultMediaType
	}
	return Attachment{ID: id, Name: name, MediaType: parsed}
}

// AttachmentStore は添付ファイルの中身の保存先を抽象化する。
type AttachmentStore interface {
	// Save はrを最後まで読んで保存し、会話の中で一意なIDを返す。失敗したら何も残さない。
	Save(ctx context.Context, sessionID, name string, r io.Reader) (id string, err error)
	// Open は存在しない添付に対して ErrAttachmentNotFound を返す。
	Open(ctx context.Context, sessionID, id string) (io.ReadSeekCloser, error)
}
