// Package stubllm はLLM実行コア（#1）ができるまでWeb UIを動かすための、開発用の代役を提供する。
package stubllm

import (
	"context"
	"iter"
	"strings"
	"time"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

const tokenInterval = 30 * time.Millisecond

// Echo は最後の発言を引用して返すだけの生成器。
type Echo struct{}

func (Echo) ModelName() string { return "stub (echo)" }

func (Echo) Generate(ctx context.Context, messages []session.Message) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		for _, token := range strings.SplitAfter(reply(messages), " ") {
			select {
			case <-ctx.Done():
				yield("", ctx.Err())
				return
			case <-time.After(tokenInterval):
			}
			if !yield(token, nil) {
				return
			}
		}
	}
}

func reply(messages []session.Message) string {
	last := messages[len(messages)-1].Content
	return "**開発用スタブの応答です。** LLM実行コアは未接続のため、 入力をそのまま返します。\n\n> " +
		strings.ReplaceAll(strings.TrimSpace(last), "\n", "\n> ")
}
