package claude

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"regexp"
	"sync"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/storage"
)

const (
	transcriptsDir = ".go-llama-chat/transcripts"
	projectsDir    = "projects"
)

var (
	// transcriptInterval は、作業中に会話の記録を保存する間隔。
	transcriptInterval = 20 * time.Second
	// projectChars は、Claude Codeが記録のフォルダーの名前で「-」に置き換える文字。
	projectChars = regexp.MustCompile(`[^A-Za-z0-9]`)
)

// transcripts は、Claude Codeの会話の記録を保存先に残し、ディスクの消えた後でも続きを頼めるようにする。
//
// Claude Codeは projects/<作業フォルダー>/<会話のID>.jsonl に記録し、--resume のときに読む。
// nilなら何もしない。手元のディスクには、記録がそのまま残るため。
type transcripts struct {
	data      storage.Store
	configDir string
}

func transcriptName(id string) string { return path.Join(transcriptsDir, id+".jsonl") }

// CanResume は、Claude Codeの会話の続きを頼めるかを返す。
func (c *Client) CanResume(ctx context.Context, id string) bool {
	if id == "" {
		return false
	}
	if c.transcripts == nil {
		return true
	}
	if !sessionIDPattern.MatchString(id) {
		return false
	}
	if f, err := c.transcripts.open(id); err == nil {
		_ = f.Close()
		return true
	}
	f, err := c.transcripts.data.Open(ctx, transcriptName(id))
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

// open は、手元にある記録を開く。作業環境のプログラムが書き込める場所なので、リンクの先はたどらない。
func (t *transcripts) open(id string) (*os.File, error) {
	root, err := os.OpenRoot(t.configDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	matches, err := fs.Glob(root.FS(), path.Join(projectsDir, "*", id+".jsonl"))
	if err != nil {
		return nil, err
	}
	for _, name := range matches {
		if f, err := openRegular(root, name); err == nil {
			return f, nil
		}
	}
	return nil, ErrFileNotFound
}

// restore は、記録が手元になければ、dirで続きを頼めるように取り出す。
func (t *transcripts) restore(ctx context.Context, id, dir string) error {
	if t == nil || id == "" || !sessionIDPattern.MatchString(id) {
		return nil
	}
	if f, err := t.open(id); err == nil {
		return f.Close()
	}
	src, err := t.data.Open(ctx, transcriptName(id))
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	root, err := os.OpenRoot(t.configDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	folder := path.Join(projectsDir, projectChars.ReplaceAllString(dir, "-"))
	if err := root.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	name := path.Join(folder, id+".jsonl")
	dst, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	if err := errors.Join(err, dst.Close()); err != nil {
		return errors.Join(err, root.Remove(name))
	}
	return nil
}

// keep は、stopを呼ぶまで記録を保存し続ける。stopは、最後の保存が終わるまで待つ。
func (t *transcripts) keep(id string) (stop func()) {
	if t == nil || !sessionIDPattern.MatchString(id) {
		return func() {}
	}
	stopped, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		var saved fileState
		ticker := time.NewTicker(transcriptInterval)
		defer ticker.Stop()
		for last := false; !last; {
			select {
			case <-ticker.C:
			case <-stopped:
				last = true
			}
			if err := t.save(id, &saved); err != nil {
				slog.Error("save claude transcript", "error", err)
			}
		}
	}()
	return sync.OnceFunc(func() {
		close(stopped)
		<-done
	})
}

// save は、前に保存したときから変わっていれば保存する。
func (t *transcripts) save(id string, saved *fileState) error {
	f, err := t.open(id)
	if errors.Is(err, ErrFileNotFound) {
		return nil // まだ書かれていない
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	state := fileState{info.ModTime(), info.Size()}
	if state == *saved {
		return nil
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	data = data[:bytes.LastIndexByte(data, '\n')+1] // 書きかけの行は、次の機会に保存する
	if err := t.data.Update(context.Background(), transcriptName(id), func([]byte) ([]byte, error) { return data, nil }); err != nil {
		return err
	}
	*saved = state
	return nil
}
