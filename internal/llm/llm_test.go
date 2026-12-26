package llm

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/config"
	"github.com/o-ga09/go-llama-chat/internal/session"
)

const chatml = "{% for m in messages %}<|im_start|>{% endfor %}"

func open(t *testing.T, model testModel, edit ...func(*config.LLM)) *Engine {
	t.Helper()
	if model.template == "" {
		model.template = chatml
	}
	if model.ctxTrain == 0 {
		model.ctxTrain = 4096
	}
	cfg := config.LLM{Model: model.write(t), ContextSize: 1024, Threads: 2}
	for _, fn := range edit {
		fn(&cfg)
	}
	e, err := Open(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, e.Close()) })
	return e
}

func user(content string) session.Message {
	return session.Message{Role: session.RoleUser, Content: content}
}

func assistant(content string) session.Message {
	return session.Message{Role: session.RoleAssistant, Content: content}
}

// collect は応答を最後まで受け取る。
func collect(ctx context.Context, e *Engine, messages ...session.Message) (pieces []string, err error) {
	for piece, err := range e.Generate(ctx, messages) {
		if err != nil {
			return pieces, err
		}
		pieces = append(pieces, piece)
	}
	return pieces, nil
}

func TestGenerate_StreamsTokens(t *testing.T) {
	e := open(t, testModel{reply: "Hi, あ!"}, func(c *config.LLM) {
		c.Temperature, c.TopK, c.TopP, c.MinP, c.RepeatPenalty = 0.8, 40, 0.95, 0.05, 1.1
	})

	pieces, err := collect(t.Context(), e, user("やあ"))

	require.NoError(t, err)
	assert.Equal(t, []string{"H", "i", ",", " ", "あ", "!"}, pieces, "複数トークンに分かれた文字は、そろってから返すこと")
	assert.Equal(t, "tiny-test", e.ModelName())

	pieces, err = collect(t.Context(), e, user("やあ"), assistant("Hi, あ!"), user("元気?"))
	require.NoError(t, err)
	assert.Equal(t, "Hi, あ!", strings.Join(pieces, ""), "会話を続けられること")
}

func TestGenerate_IsNotAffectedByOtherConversations(t *testing.T) {
	e := open(t, testModel{reply: "ok", trigger: 'Z'}, func(c *config.LLM) { c.MaxTokens = 3 })

	pieces, err := collect(t.Context(), e, user("Zについて教えて"))
	require.NoError(t, err)
	require.Equal(t, "!!!", strings.Join(pieces, ""), "前提: モデルが会話の内容に反応すること")

	pieces, err = collect(t.Context(), e, user("こんにちは"))
	require.NoError(t, err)
	assert.Equal(t, "ok", strings.Join(pieces, ""), "前の会話の内容が残っていないこと")
}

func TestGenerate_MaxTokens(t *testing.T) {
	e := open(t, testModel{reply: "ab", loop: true}, func(c *config.LLM) { c.MaxTokens = 5 })

	pieces, err := collect(t.Context(), e, user("やあ"))

	require.NoError(t, err)
	assert.Equal(t, "ababa", strings.Join(pieces, ""))
}

func TestGenerate_StopsWhenContextIsFull(t *testing.T) {
	e := open(t, testModel{reply: "ab", loop: true}, func(c *config.LLM) { c.ContextSize = 256 })

	pieces, err := collect(t.Context(), e, user("やあ"))

	require.NoError(t, err)
	assert.NotEmpty(t, pieces)
	assert.Less(t, len(pieces), 256)
}

func TestGenerate_Cancel(t *testing.T) {
	e := open(t, testModel{reply: "ab", loop: true, ctxTrain: 100_000}, func(c *config.LLM) { c.ContextSize = 100_000 })

	t.Run("異常系: 生成中にキャンセルすると、すぐに止まる", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var pieces int
		var got error
		for _, err := range e.Generate(ctx, []session.Message{user("やあ")}) {
			if err != nil {
				got = err
				continue
			}
			pieces++
			cancel()
		}
		require.ErrorIs(t, got, context.Canceled)
		assert.Less(t, pieces, 10_000)
	})

	t.Run("異常系: 開始前にキャンセルされていたら生成しない", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		pieces, err := collect(ctx, e, user("やあ"))
		require.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, pieces)
	})

	t.Run("正常系: 受け手が途中でやめても、次の応答を生成できる", func(t *testing.T) {
		for range 2 {
			var got string
			for piece, err := range e.Generate(t.Context(), []session.Message{user("やあ")}) {
				require.NoError(t, err)
				if got += piece; len(got) == 3 {
					break
				}
			}
			assert.Equal(t, "aba", got)
		}
	})

	t.Run("異常系: 他の応答を待っている間もキャンセルできる", func(t *testing.T) {
		for _, err := range e.Generate(t.Context(), []session.Message{user("1つ目")}) {
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
			_, err := collect(ctx, e, user("2つ目"))
			cancel()
			require.ErrorIs(t, err, context.DeadlineExceeded)
			break
		}
	})
}

func TestGenerate_AfterClose(t *testing.T) {
	e := open(t, testModel{reply: "a"})
	require.NoError(t, e.Close())

	_, err := collect(t.Context(), e, user("やあ"))

	assert.Error(t, err)
}

func TestGenerate_CloseDuringGeneration(t *testing.T) {
	e := open(t, testModel{reply: "ab", loop: true, ctxTrain: 100_000}, func(c *config.LLM) { c.ContextSize = 100_000 })
	started, closed := make(chan struct{}), make(chan error, 1)
	go func() {
		<-started
		closed <- e.Close()
	}()

	var got error
	pieces := 0
	for _, err := range e.Generate(t.Context(), []session.Message{user("やあ")}) {
		if got = err; err == nil {
			if pieces++; pieces == 1 {
				close(started)
			}
		}
	}

	require.Error(t, got, "途中で終わった応答を、完了した応答として扱わないこと")
	require.NoError(t, <-closed)
}

func TestPrompt(t *testing.T) {
	e := open(t, testModel{reply: "a"}, func(c *config.LLM) { c.SystemPrompt = "簡潔に" })

	got, err := e.prompt([]session.Message{user("質問1"), assistant("回答1"), user("質問2")})

	require.NoError(t, err)
	assert.Equal(t, "<|im_start|>system\n簡潔に<|im_end|>\n"+
		"<|im_start|>user\n質問1<|im_end|>\n<|im_start|>assistant\n回答1<|im_end|>\n"+
		"<|im_start|>user\n質問2<|im_end|>\n<|im_start|>assistant\n", got)
}

func TestPrompt_Attachments(t *testing.T) {
	image := session.Attachment{Name: "猫.png", MediaType: "image/png"}
	pdf := session.Attachment{Name: "資料.pdf", MediaType: "application/pdf"}
	const note = "（添付ファイル: 猫.png、資料.pdf。中身は読み取れません）"
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{"正常系: 本文の前に、ファイル名と中身を読めないことを添える", "これは？", note + "\n\nこれは？"},
		{"正常系: 添付だけの発言", "", note},
	}
	e := open(t, testModel{reply: "ok"})
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := user(tt.content)
			m.Attachments = []session.Attachment{image, pdf}

			prompt, err := e.prompt([]session.Message{m})

			require.NoError(t, err)
			assert.Contains(t, prompt, "user\n"+tt.want+"<|im_end|>")
		})
	}
}

func TestPrompt_DropsOldMessagesToFitContext(t *testing.T) {
	e := open(t, testModel{reply: "a"}, func(c *config.LLM) { c.SystemPrompt = "SYSTEM" })
	var history []session.Message
	for _, id := range strings.Split("1 2 3 4 5 6 7 8 9", " ") {
		history = append(history, user("Q"+id+strings.Repeat(".", 100)), assistant("A"+id))
	}

	got, err := e.prompt(append(history, user("LAST")))

	require.NoError(t, err)
	assert.Contains(t, got, "SYSTEM", "システムプロンプトは残すこと")
	assert.Contains(t, got, "LAST")
	assert.Contains(t, got, "A9")
	assert.NotContains(t, got, "Q1.")
	_, afterSystem, _ := strings.Cut(got, "<|im_end|>\n")
	assert.True(t, strings.HasPrefix(afterSystem, "<|im_start|>user\n"), "残した履歴はユーザーの発言から始めること: %q", got)

	pieces, err := collect(t.Context(), e, append(history, user("LAST"))...)
	require.NoError(t, err)
	assert.Equal(t, []string{"a"}, pieces)
}

func TestPrompt_LastMessageTooLong(t *testing.T) {
	e := open(t, testModel{reply: "a"})

	_, err := collect(t.Context(), e, user("前の発言"), assistant("a"), user(strings.Repeat("x", 2000)))

	assert.ErrorIs(t, err, ErrPromptTooLong)
}

func TestOpen_ContextSizeIsCappedByModel(t *testing.T) {
	capped := open(t, testModel{reply: "a", ctxTrain: 512}, func(c *config.LLM) { c.ContextSize = 4096 })
	assert.Equal(t, 512, capped.ContextSize())

	asConfigured := open(t, testModel{reply: "a", ctxTrain: 4096}, func(c *config.LLM) { c.ContextSize = 512 })
	assert.Equal(t, 512, asConfigured.ContextSize())
}

func TestOpen_Errors(t *testing.T) {
	broken := filepath.Join(t.TempDir(), "broken.gguf")
	require.NoError(t, os.WriteFile(broken, []byte("not a model"), 0o600))
	noTemplate := testModel{reply: "a", ctxTrain: 512}.write(t)
	tests := []struct {
		name string
		cfg  config.LLM
		want string
	}{
		{"異常系: モデルファイルがない", config.LLM{Model: "/nonexistent.gguf"}, "no such file"},
		{"異常系: GGUFではないファイル", config.LLM{Model: broken}, "broken.gguf"},
		{"異常系: チャットテンプレートがないモデル", config.LLM{Model: noTemplate}, "chat-template"},
		{"異常系: 対応していないチャットテンプレート", config.LLM{Model: noTemplate, ChatTemplate: "unknown"}, "chat-template"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.cfg.ContextSize = 256
			_, err := Open(tt.cfg)
			assert.ErrorContains(t, err, tt.want)
		})
	}

	t.Run("正常系: テンプレートを指定すれば、埋め込まれていないモデルも使える", func(t *testing.T) {
		e, err := Open(config.LLM{Model: noTemplate, ContextSize: 256, ChatTemplate: "chatml"})
		require.NoError(t, err)
		assert.NoError(t, e.Close())
	})
}

func TestParams_Seed(t *testing.T) {
	fixed := Engine{cfg: config.LLM{Seed: 42}}
	assert.Equal(t, uint32(42), fixed.params().Seed)

	random := Engine{}
	seeds := map[uint32]bool{}
	for range 8 {
		seeds[random.params().Seed] = true
	}
	assert.Greater(t, len(seeds), 1, "0なら応答のたびに変えること")
}

func TestAskYesNo(t *testing.T) {
	tests := []struct {
		name, reply string
		want        bool
	}{
		{"正常系: 「はい」に近い応答をするモデル", "\xe3\x81\xaf", true},
		{"正常系: 「いいえ」に近い応答をするモデル", "\xe3\x81\x84", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := open(t, testModel{reply: tt.reply})

			got, err := e.AskYesNo(t.Context(), "作業が必要ですか")

			require.NoError(t, err, "モデルが何を生成しようとしても、2通りの答えに収まること")
			assert.Equal(t, tt.want, got)
			pieces, err := collect(t.Context(), e, user("やあ"))
			require.NoError(t, err)
			assert.Equal(t, tt.reply, strings.Join(pieces, ""), "その後の会話に影響しないこと")
		})
	}
}

func TestAskYesNo_Canceled(t *testing.T) {
	e := open(t, testModel{reply: "ok"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := e.AskYesNo(ctx, "作業が必要ですか")

	require.ErrorIs(t, err, context.Canceled)
}
