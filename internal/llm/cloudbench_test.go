//go:build cloudbench

package llm

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	llama "github.com/goccy/go-llama"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/cloudbench"
	"github.com/o-ga09/go-llama-chat/internal/config"
	"github.com/o-ga09/go-llama-chat/internal/session"
)

// TestCloudGenerate は、Cloud Runでの実測（#17）のために、モデルの読み込みと生成の速さを、スレッド数ごとに測る。
func TestCloudGenerate(t *testing.T) {
	cloudbench.Report("llm.host", cloudbench.Host())
	stop := cloudbench.WatchMemory()
	cfg := config.LLM{Model: os.Getenv("CLOUDBENCH_MODEL"), ContextSize: 4096}
	require.NotEmpty(t, cfg.Model, "CLOUDBENCH_MODEL にGGUFファイルを指定すること")
	question := strings.Repeat("Cloud Runは、コンテナをサーバーの管理なしで動かすサービスです。", 20) + "要点を説明してください。"
	for threads := 1; threads <= runtime.NumCPU(); threads *= 2 {
		cfg.Threads = threads
		started := time.Now()
		engine, err := Open(cfg)
		require.NoError(t, err)
		// 2回目からは、ファイルがメモリに残っているぶん速い。
		cloudbench.Report("llm.loaded", map[string]any{"threads": threads, "seconds": time.Since(started)})
		prompt, err := engine.prompt([]session.Message{{Role: session.RoleUser, Content: question}})
		require.NoError(t, err)
		result, err := engine.llamaCtx.Stream(prompt, llama.Params{NPredict: 64, IgnoreEOS: true}, func(string) {})
		require.NoError(t, err)
		cloudbench.Report("llm.generated", map[string]any{
			"threads": threads, "prompt_tokens": result.NPrompt, "reply_tokens": result.NDecoded,
			"prompt_tokens_per_second": float64(result.NPrompt) / result.Timings.PromptMS * 1000,
			"reply_tokens_per_second":  float64(result.NDecoded) / result.Timings.DecodeMS * 1000,
		})
		require.NoError(t, engine.Close())
	}
	cloudbench.Report("llm.memory", stop())
}
