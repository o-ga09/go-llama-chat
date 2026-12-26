package stubllm_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/session"
	"github.com/o-ga09/go-llama-chat/internal/stubllm"
)

func TestEcho_Generate(t *testing.T) {
	messages := []session.Message{{Role: session.RoleUser, Content: "1行目\n2行目"}}

	t.Run("正常系: スタブであることを明示し、入力を引用する", func(t *testing.T) {
		var got strings.Builder
		for token, err := range (stubllm.Echo{}).Generate(t.Context(), messages) {
			require.NoError(t, err)
			got.WriteString(token)
		}
		assert.Contains(t, got.String(), "スタブ")
		assert.Contains(t, got.String(), "> 1行目\n> 2行目")
	})

	t.Run("異常系: キャンセルされたら止まる", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		for token, err := range (stubllm.Echo{}).Generate(ctx, messages) {
			assert.Empty(t, token)
			assert.ErrorIs(t, err, context.Canceled)
		}
	})
}
