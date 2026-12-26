// Package atomicfile はファイルを不可分に書き換える。
package atomicfile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Write は一時ファイルからのrenameで書き込み、CLIやObsidianに書きかけの内容を読ませない。
func Write(path string, data []byte) error {
	return WriteFrom(path, bytes.NewReader(data))
}

// WriteFrom は、大きな内容をメモリに載せずに書き込む Write。rの読み込みに失敗したら何も残さない。
func WriteFrom(path string, r io.Reader) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // rename成功後は対象がなく何も起きない

	_, writeErr := io.Copy(tmp, r)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	return nil
}
