// Package storage は、アプリのデータの保存先として、VaultとCloud Storageを同じように使えるようにする。
//
// 名前は、どちらでも「/」で区切った相対パスにする。
package storage

import (
	"context"
	"io"
)

// Store はデータの保存先。
type Store interface {
	// Read は、なければ fs.ErrNotExist を返す。
	Read(ctx context.Context, name string) ([]byte, error)
	// Open は、必要な範囲だけを読めるように開く。なければ fs.ErrNotExist を返す。ctxは、閉じるまで有効でなければならない。
	Open(ctx context.Context, name string) (io.ReadSeekCloser, error)
	// Update は読み込み・fnの適用・保存を不可分に行う。まだなければ、fnにはnilを渡す。
	// ほかの更新と重なると、読み直してfnを呼び直すことがある。
	Update(ctx context.Context, name string, fn func(old []byte) ([]byte, error)) error
	// Append は末尾に書き足す。なければ作る。
	Append(ctx context.Context, name string, data []byte) error
	// Create はrを最後まで読んで保存する。すでにあれば、上書きせずに fs.ErrExist を返す。失敗したら何も残さない。
	Create(ctx context.Context, name string, r io.Reader) error
}
