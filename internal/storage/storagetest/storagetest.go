// Package storagetest は、テストのためのCloud Storageを用意する。
package storagetest

import (
	"testing"

	"github.com/fsouza/fake-gcs-server/fakestorage"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/storage"
)

// NewBucket は、偽のCloud Storageをこのプロセスの中で動かし、空の保存先を開く。
func NewBucket(t *testing.T) *storage.Bucket {
	t.Helper()
	server, err := fakestorage.NewServerWithOptions(fakestorage.Options{Scheme: "http", Host: "127.0.0.1"})
	require.NoError(t, err)
	t.Cleanup(server.Stop)
	server.CreateBucketWithOpts(fakestorage.CreateBucketOpts{Name: "test"})
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL())
	b, err := storage.OpenBucket(t.Context(), "gs://test/data")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, b.Close()) })
	return b
}
