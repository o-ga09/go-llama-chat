package storage

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	mathrand "math/rand/v2"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
)

const (
	// operationTimeout は、小さな読み書きを諦めるまでの時間。クライアントは、期限がなければいつまでもやり直す。
	operationTimeout = 30 * time.Second
	minConflictWait  = 20 * time.Millisecond
	maxConflictWait  = time.Second

	// writeIDKey は、どの更新が書き込んだかを見分けるためのメタデータ。
	writeIDKey = "write-id"
)

// Bucket はCloud Storageのバケットに保存する。
//
// 世代番号を条件にして書き込み、別のプロセスの更新を上書きしない。
type Bucket struct {
	client *storage.Client
	bucket *storage.BucketHandle
	name   string
	prefix string
}

var _ Store = (*Bucket)(nil)

// OpenBucket は「gs://バケット/フォルダー」の形の場所を開き、読めることを確かめる。フォルダーは省ける。
// 認証には、Google Cloudのアプリケーションのデフォルト認証情報を使う。
func OpenBucket(ctx context.Context, location string) (*Bucket, error) {
	u, err := url.Parse(location)
	if err != nil || u.Scheme != "gs" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("invalid bucket %q: want gs://bucket/folder", location)
	}
	// 読み込みも、書き込みと同じJSON APIにそろえる。
	client, err := storage.NewClient(ctx, storage.WithJSONReads())
	if err != nil {
		return nil, fmt.Errorf("open bucket: %w", err)
	}
	b := &Bucket{client: client, bucket: client.Bucket(u.Host), name: u.Host, prefix: strings.Trim(u.Path, "/")}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	if _, err := b.bucket.Objects(ctx, &storage.Query{Prefix: b.prefix}).Next(); err != nil && !errors.Is(err, iterator.Done) {
		return nil, errors.Join(fmt.Errorf("open bucket %s: %w", location, err), client.Close())
	}
	return b, nil
}

// Close は接続を閉じる。
func (b *Bucket) Close() error {
	return b.client.Close()
}

// URL は、保存したものの場所を「gs://」から始まる形で返す。
func (b *Bucket) URL(name string) string {
	return "gs://" + b.name + "/" + path.Join(b.prefix, name)
}

func (b *Bucket) object(name string) *storage.ObjectHandle {
	return b.bucket.Object(path.Join(b.prefix, name))
}

func (b *Bucket) Read(ctx context.Context, name string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	data, _, err := b.read(ctx, name)
	return data, err
}

func (b *Bucket) read(ctx context.Context, name string) (data []byte, generation int64, err error) {
	r, err := b.object(name).NewReader(ctx)
	if err != nil {
		return nil, 0, wrap("read", name, err)
	}
	defer func() { _ = r.Close() }()
	data, err = io.ReadAll(r)
	if err != nil {
		return nil, 0, wrap("read", name, err)
	}
	return data, r.Attrs.Generation, nil
}

func (b *Bucket) Update(ctx context.Context, name string, fn func([]byte) ([]byte, error)) error {
	return b.UpdateWithMetadata(ctx, name, func(old []byte) ([]byte, map[string]string, error) {
		data, err := fn(old)
		return data, nil, err
	})
}

// UpdateWithMetadata は、List で取り出せる短い情報も一緒に保存する Update。
func (b *Bucket) UpdateWithMetadata(ctx context.Context, name string, fn func([]byte) ([]byte, map[string]string, error)) error {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	id := rand.Text()
	for wait := minConflictWait; ; wait = min(wait*2, maxConflictWait) {
		old, generation, err := b.read(ctx, name)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		data, metadata, err := fn(old)
		if err != nil {
			return err
		}
		condition := storage.Conditions{GenerationMatch: generation}
		if generation == 0 {
			condition = storage.Conditions{DoesNotExist: true}
		}
		w := b.object(name).If(condition).NewWriter(ctx)
		w.Metadata = map[string]string{writeIDKey: id}
		maps.Copy(w.Metadata, metadata)
		w.ChunkSize = len(data) + 1 // 既定では、小さくても16MiBのバッファーを確保する
		_, err = w.Write(data)
		err = errors.Join(err, w.Close())
		if !isConflict(err) {
			return wrap("write", name, err)
		}
		// 書き込めたのに応答が届かず、クライアントがやり直して重複と判断されることがある。
		if attrs, err := b.object(name).Attrs(ctx); err == nil && attrs.Metadata[writeIDKey] == id {
			return nil
		}
		select {
		case <-time.After(mathrand.N(wait)):
		case <-ctx.Done():
			return wrap("write", name, ctx.Err())
		}
	}
}

// Append は、全体を読んで書き直す。Cloud Storageのオブジェクトには、書き足せない。
func (b *Bucket) Append(ctx context.Context, name string, data []byte) error {
	return b.Update(ctx, name, func(old []byte) ([]byte, error) { return append(old, data...), nil })
}

// Create は、大きな内容もメモリに載せずに、少しずつ送る。
func (b *Bucket) Create(ctx context.Context, name string, r io.Reader) error {
	// 送り終えてから重複に気付くのを避ける。間に作られたものは、書き込みの条件で防ぐ。
	_, err := b.object(name).Attrs(ctx)
	if err == nil {
		return fmt.Errorf("create %s: %w", name, fs.ErrExist)
	}
	if err = wrap("create", name, err); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return wrap("create", name, upload(ctx, b.object(name).If(storage.Conditions{DoesNotExist: true}), r))
}

func upload(ctx context.Context, object *storage.ObjectHandle, r io.Reader) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w := object.NewWriter(ctx)
	if _, err := io.Copy(w, r); err != nil {
		cancel() // Closeの前に取り消さないと、途中までの内容が保存される
		_ = w.Close()
		return err
	}
	return w.Close()
}

func (b *Bucket) Replace(ctx context.Context, name string, r io.Reader) error {
	// 同じ内容を書き直すだけなので、条件を付けなくてもやり直してよい。
	return wrap("replace", name, upload(ctx, b.object(name).Retryer(storage.WithPolicy(storage.RetryAlways)), r))
}

func (b *Bucket) Remove(ctx context.Context, name string) error {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	err := b.object(name).Retryer(storage.WithPolicy(storage.RetryAlways)).Delete(ctx)
	if err = wrap("remove", name, err); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (b *Bucket) Walk(ctx context.Context, folder string) ([]Entry, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	query := &storage.Query{Prefix: path.Join(b.prefix, folder) + "/"}
	if err := query.SetAttrSelection([]string{"Name", "Updated"}); err != nil {
		return nil, err
	}
	var entries []Entry
	for it := b.bucket.Objects(ctx, query); ; {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return entries, nil
		}
		if err != nil {
			return nil, wrap("list", folder, err)
		}
		name := attrs.Name
		if b.prefix != "" {
			name = strings.TrimPrefix(name, b.prefix+"/")
		}
		entries = append(entries, Entry{Name: name, UpdatedAt: attrs.Updated})
	}
}

// Object は List の結果。
type Object struct {
	// Name は、指定したフォルダーからの相対パス。
	Name     string
	Metadata map[string]string
}

// List は、フォルダーの直下にあるものを名前順に返す。中身は読まない。
func (b *Bucket) List(ctx context.Context, folder string) ([]Object, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	prefix := path.Join(b.prefix, folder) + "/"
	query := &storage.Query{Prefix: prefix, Delimiter: "/"}
	if err := query.SetAttrSelection([]string{"Name", "Metadata"}); err != nil {
		return nil, err
	}
	var objects []Object
	for it := b.bucket.Objects(ctx, query); ; {
		attrs, err := it.Next()
		if errors.Is(err, iterator.Done) {
			return objects, nil
		}
		if err != nil {
			return nil, wrap("list", folder, err)
		}
		if attrs.Name != "" { // 空なら、中のフォルダー
			delete(attrs.Metadata, writeIDKey)
			objects = append(objects, Object{Name: strings.TrimPrefix(attrs.Name, prefix), Metadata: attrs.Metadata})
		}
	}
}

func (b *Bucket) Open(ctx context.Context, name string) (io.ReadSeekCloser, error) {
	attrs, err := b.object(name).Attrs(ctx)
	if err != nil {
		return nil, wrap("open", name, err)
	}
	return &objectReader{ctx: ctx, object: b.object(name).Generation(attrs.Generation), size: attrs.Size}, nil
}

// objectReader は、読み始めるときに、その位置から後ろを取得する。
type objectReader struct {
	ctx          context.Context
	object       *storage.ObjectHandle
	size, offset int64
	body         *storage.Reader
}

func (r *objectReader) Read(p []byte) (int, error) {
	if r.offset >= r.size {
		return 0, io.EOF
	}
	if r.body == nil {
		body, err := r.object.NewRangeReader(r.ctx, r.offset, -1)
		if err != nil {
			return 0, wrap("read", r.object.ObjectName(), err)
		}
		r.body = body
	}
	n, err := r.body.Read(p)
	r.offset += int64(n)
	return n, err
}

func (r *objectReader) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += r.offset
	case io.SeekEnd:
		offset += r.size
	}
	if offset < 0 {
		return 0, errors.New("seek before the start of the object")
	}
	if offset != r.offset {
		_ = r.Close()
		r.offset = offset
	}
	return offset, nil
}

func (r *objectReader) Close() error {
	if r.body == nil {
		return nil
	}
	body := r.body
	r.body = nil
	return body.Close()
}

func isConflict(err error) bool {
	apiErr, ok := errors.AsType[*googleapi.Error](err)
	return ok && apiErr.Code == http.StatusPreconditionFailed
}

// wrap は、Cloud Storageのエラーをファイルと同じ種類にそろえる。
func wrap(operation, name string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, storage.ErrObjectNotExist):
		err = fs.ErrNotExist
	case isConflict(err):
		err = fs.ErrExist
	}
	return fmt.Errorf("%s %s: %w", operation, name, err)
}
