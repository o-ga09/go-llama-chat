// Package atomicfile はファイルを不可分に書き換える。
package atomicfile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Write は一時ファイルからのrenameで書き込み、CLIやObsidianに書きかけの内容を読ませない。
func Write(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // rename成功後は対象がなく何も起きない

	_, writeErr := tmp.Write(data)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	return nil
}
