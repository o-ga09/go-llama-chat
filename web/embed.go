// Package web はビルド済みのWeb UIをバイナリに埋め込む。
package web

import (
	"embed"
	"io/fs"
)

// UIが未ビルドでもGoのコンパイルが通るよう、dist/.gitkeep だけをコミットしている。
//
//go:embed all:dist
var dist embed.FS

// Dist はビルド済みUIのルートを返す。未ビルドの場合は index.html を含まない。
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // 埋め込みパスは定数なので起こらない
	}
	return sub
}
