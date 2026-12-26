// Package web はビルド済みのWeb UIをバイナリに埋め込む。
package web

import (
	"embed"
	"io/fs"
)

// distはコミットしていないため、先に npm run build を実行しないとコンパイルできない。
//
//go:embed all:dist
var dist embed.FS

// Dist はビルド済みUIのルートを返す。
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // 埋め込みパスは定数なので起こらない
	}
	return sub
}
