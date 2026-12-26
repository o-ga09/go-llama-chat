package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"path"
	"strings"

	"github.com/o-ga09/go-llama-chat/internal/storage"
)

// summaryKey は、一覧に使う Summary を入れておくメタデータ。
// 会話と一緒に書き換わるため、別の索引と違って、会話とずれることがない。
const summaryKey = "summary"

// NoteExporter は、求められたときに、会話をObsidianで読めるノートに書き出す。
type NoteExporter interface {
	// ExportNote は書き出した場所を返す。存在しない会話に対しては ErrNotFound を返す。
	ExportNote(ctx context.Context, id string) (location string, err error)
}

// BucketRepository はCloud Storageに、VaultRepository と同じ配置で会話を保存する。
//
// 別のプロセスが同じ会話を更新しても、どちらの変更も残る。ノート（<id>.md）は ExportNote でだけ作る。
type BucketRepository struct {
	bucket *storage.Bucket
}

var (
	_ Repository   = (*BucketRepository)(nil)
	_ NoteExporter = (*BucketRepository)(nil)
)

func NewBucketRepository(b *storage.Bucket) *BucketRepository {
	return &BucketRepository{bucket: b}
}

func (r *BucketRepository) Create(ctx context.Context, s *Session) error {
	return r.bucket.UpdateWithMetadata(ctx, documentName(s.ID), func(old []byte) ([]byte, map[string]string, error) {
		if old != nil {
			return nil, nil, fmt.Errorf("create session %s: %w", s.ID, fs.ErrExist)
		}
		return encodeWithSummary(s)
	})
}

func (r *BucketRepository) Get(ctx context.Context, id string) (*Session, error) {
	if !idPattern.MatchString(id) {
		return nil, ErrNotFound
	}
	data, err := r.bucket.Read(ctx, documentName(id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return decode(id, data)
}

func (r *BucketRepository) List(ctx context.Context) ([]Summary, error) {
	objects, err := r.bucket.List(ctx, chatsDir)
	if err != nil {
		return nil, err
	}
	summaries := []Summary{}
	for _, o := range objects {
		id, isJSON := strings.CutSuffix(o.Name, ".json")
		if !isJSON || !idPattern.MatchString(id) {
			continue
		}
		var summary Summary
		if json.Unmarshal([]byte(o.Metadata[summaryKey]), &summary) != nil {
			// このアプリ以外が置いた会話には、要約がない。
			s, err := r.Get(ctx, id)
			if err != nil {
				slog.Warn("skip unreadable session", "id", id, "error", err)
				continue
			}
			summary = s.Summary
		}
		summaries = append(summaries, summary)
	}
	sortByUpdate(summaries)
	return summaries, nil
}

func (r *BucketRepository) Update(ctx context.Context, id string, fn func(*Session)) (*Session, error) {
	if !idPattern.MatchString(id) {
		return nil, ErrNotFound
	}
	var updated *Session
	err := r.bucket.UpdateWithMetadata(ctx, documentName(id), func(old []byte) ([]byte, map[string]string, error) {
		if old == nil {
			return nil, nil, ErrNotFound
		}
		s, err := decode(id, old)
		if err != nil {
			return nil, nil, err
		}
		fn(s)
		updated = s
		return encodeWithSummary(s)
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func (r *BucketRepository) ExportNote(ctx context.Context, id string) (string, error) {
	s, err := r.Get(ctx, id)
	if err != nil {
		return "", err
	}
	name := path.Join(chatsDir, id+".md")
	if err := r.bucket.Update(ctx, name, func([]byte) ([]byte, error) { return renderMarkdown(s), nil }); err != nil {
		return "", err
	}
	return r.bucket.URL(name), nil
}

func documentName(id string) string {
	return path.Join(chatsDir, id+".json")
}

func encodeWithSummary(s *Session) ([]byte, map[string]string, error) {
	data, err := encode(s)
	if err != nil {
		return nil, nil, err
	}
	summary, err := json.Marshal(s.Summary)
	if err != nil {
		return nil, nil, fmt.Errorf("encode summary of session %s: %w", s.ID, err)
	}
	return data, map[string]string{summaryKey: string(summary)}, nil
}

// BucketAttachmentStore はCloud Storageに、VaultAttachmentStore と同じ配置で添付ファイルを保存する。
type BucketAttachmentStore struct {
	bucket *storage.Bucket
}

var _ AttachmentStore = (*BucketAttachmentStore)(nil)

func NewBucketAttachmentStore(b *storage.Bucket) *BucketAttachmentStore {
	return &BucketAttachmentStore{bucket: b}
}

func (s *BucketAttachmentStore) Save(ctx context.Context, sessionID, name string, r io.Reader) (string, error) {
	if !idPattern.MatchString(sessionID) {
		return "", ErrNotFound
	}
	id := newAttachmentID(name)
	if err := s.bucket.Create(ctx, path.Join(chatsDir, attachmentsDir, sessionID, id), r); err != nil {
		return "", err
	}
	return id, nil
}

func (s *BucketAttachmentStore) Open(ctx context.Context, sessionID, id string) (io.ReadSeekCloser, error) {
	if !idPattern.MatchString(sessionID) || !attachmentIDPattern.MatchString(id) {
		return nil, ErrAttachmentNotFound
	}
	content, err := s.bucket.Open(ctx, path.Join(chatsDir, attachmentsDir, sessionID, id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrAttachmentNotFound
	}
	return content, err
}
