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
	"io/fs"
	"os"
	"path"
	"slices"

	"github.com/o-ga09/go-llama-chat/internal/storage"
)

// maxKeptFile は、次のジョブに引き継ぐ1つのファイルの大きさの上限。
const maxKeptFile = 100 << 20

// maxKeptWork は、次のジョブに引き継ぐ作業場所の、合計の上限。
const maxKeptWork = 1 << 30

// remadeDirs は、入れ直せるため、引き継がないフォルダー。
var remadeDirs = []string{"node_modules", "__pycache__", "venv", ".venv"}

// folder は、1つの書庫にまとめるフォルダーの中身。
type folder struct {
	files []archiveFile
	size  int64
	// sum は、名前・大きさ・更新日時から求めた値。変わっていなければ、保存し直さずに済む。
	sum     string
	skipped []string // 大きすぎて含めなかったファイル
}

type archiveFile struct {
	name string
	info fs.FileInfo
}

// listFolder は、書庫に入れるものを調べる。作業環境のプログラムが書き込める場所なので、リンクの先はたどらない。
func listFolder(root *os.Root, skipDirs []string, maxFile int64) (folder, error) {
	var f folder
	sum := sha256.New()
	err := fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) || name == "." && err == nil {
			return nil // 見ている間に消えた
		}
		if err != nil {
			return err
		}
		if d.IsDir() && slices.Contains(skipDirs, d.Name()) {
			return fs.SkipDir
		}
		info, err := d.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		switch {
		case info.Mode().IsRegular():
			if maxFile > 0 && info.Size() > maxFile {
				f.skipped = append(f.skipped, name)
				return nil
			}
			f.size += info.Size()
			_, _ = fmt.Fprintf(sum, "%q %d %d %o\n", name, info.Size(), info.ModTime().Unix(), info.Mode())
		case d.IsDir(), info.Mode()&fs.ModeSymlink != 0:
			_, _ = fmt.Fprintf(sum, "%q %o\n", name, info.Mode())
		default:
			return nil // パイプやソケットは残せない
		}
		f.files = append(f.files, archiveFile{name, info})
		return nil
	})
	f.sum = hex.EncodeToString(sum.Sum(nil))
	return f, err
}

// zeros は、書庫にまとめる間に短くなったファイルを埋める。
type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func (f folder) write(root *os.Root, w io.Writer) error {
	gz, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		return err
	}
	archive := tar.NewWriter(gz)
	for _, file := range f.files {
		if err := file.write(root, archive); err != nil {
			return fmt.Errorf("archive %s: %w", file.name, err)
		}
	}
	return errors.Join(archive.Close(), gz.Close())
}

func (f archiveFile) write(root *os.Root, archive *tar.Writer) error {
	link := ""
	var content *os.File
	var err error
	switch {
	case f.info.Mode()&fs.ModeSymlink != 0:
		link, err = root.Readlink(f.name)
	case f.info.Mode().IsRegular():
		content, err = openRegular(root, f.name)
		if errors.Is(err, ErrFileNotFound) {
			return nil
		}
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	header, err := tar.FileInfoHeader(f.info, link)
	if err != nil {
		return err
	}
	header.Name = f.name
	header.Uname, header.Gname, header.Uid, header.Gid = "", "", 0, 0
	if err := archive.WriteHeader(header); err != nil || content == nil {
		return err
	}
	defer func() { _ = content.Close() }()
	// 裏で動くプログラムが書いている途中でも、ヘッダーに書いた大きさにそろえる。
	_, err = io.CopyN(archive, io.MultiReader(content, zeros{}), header.Size)
	return err
}

// readArchive は、folder.write で作った書庫を展開する。更新日時も戻し、道具に古いものだと誤解させない。
func readArchive(root *os.Root, r io.Reader) error {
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
		name := path.Clean(header.Name)
		switch header.Typeflag {
		case tar.TypeDir:
			err = root.MkdirAll(name, 0o755)
		case tar.TypeReg:
			err = writeTo(root, name, archive, os.FileMode(header.Mode)&0o755|0o600)
			if err == nil {
				err = root.Chtimes(name, header.ModTime, header.ModTime)
			}
		case tar.TypeSymlink:
			if err = root.MkdirAll(path.Dir(name), 0o755); err == nil {
				err = root.Symlink(header.Linkname, name)
			}
		}
		if err != nil {
			return fmt.Errorf("extract %s: %w", name, err)
		}
	}
}

// saveFolder は、フォルダーの中身を1つの書庫にして、保存先に置く。
func saveFolder(ctx context.Context, data storage.Store, name string, root *os.Root, f folder) error {
	r, w := io.Pipe()
	written := make(chan struct{})
	go func() {
		defer close(written)
		_ = w.CloseWithError(f.write(root, w))
	}()
	err := data.Replace(ctx, name, r)
	_ = r.CloseWithError(err) // 途中で諦めたときに、書く側も終わらせる
	<-written
	return err
}

// restoreFolder は、保存した書庫を target に戻す。保存していなければ何もしない。途中で失敗したら、何も残さない。
func restoreFolder(ctx context.Context, data storage.Store, name, target string) (err error) {
	src, err := data.Open(ctx, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	tmp, err := os.MkdirTemp(path.Dir(target), ".tmp-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()
	root, err := os.OpenRoot(tmp)
	if err != nil {
		return err
	}
	if err := errors.Join(readArchive(root, src), root.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}
