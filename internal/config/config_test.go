package config_test

import (
	"flag"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/o-ga09/go-llama-chat/internal/config"
)

// load は設定ファイル・環境変数・フラグを与えて設定を読み込む。
func load(t *testing.T, file string, env map[string]string, args ...string) (config.LLM, error) {
	t.Helper()
	if file != "" {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte(file), 0o600))
		args = append([]string{"-config", path}, args...)
	}
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	loader := config.BindLLM(fs)
	require.NoError(t, fs.Parse(args))
	return loader.Load(func(name string) (string, bool) {
		v, ok := env[name]
		return v, ok
	})
}

func TestLoad_Precedence(t *testing.T) {
	const file = "model: file.gguf\ntemperature: 0.1\n"
	env := map[string]string{"GO_LLAMA_CHAT_MODEL": "env.gguf", "GO_LLAMA_CHAT_TEMPERATURE": "0.2"}
	tests := []struct {
		name        string
		file        string
		env         map[string]string
		args        []string
		model       string
		temperature float64
	}{
		{"正常系: 指定がなければ既定値", "", nil, []string{"-model", "m.gguf"}, "m.gguf", 0.8},
		{"正常系: 設定ファイルは既定値に優先する", file, nil, nil, "file.gguf", 0.1},
		{"正常系: 環境変数は設定ファイルに優先する", file, env, nil, "env.gguf", 0.2},
		{"正常系: フラグは環境変数に優先する", file, env, []string{"-model", "flag.gguf", "-temperature", "0"}, "flag.gguf", 0},
		{"正常系: 項目ごとに優先順位を適用する", file, nil, []string{"-temperature", "0.3"}, "file.gguf", 0.3},
		{"正常系: モデルは指定しなくてもよい", "temperature: 0.1\n", nil, nil, "", 0.1},
		{"正常系: 空の環境変数は未指定として扱う", file, map[string]string{"GO_LLAMA_CHAT_MODEL": ""}, nil, "file.gguf", 0.1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := load(t, tt.file, tt.env, tt.args...)
			require.NoError(t, err)
			assert.Equal(t, tt.model, got.Model)
			assert.InDelta(t, tt.temperature, got.Temperature, 1e-9)
		})
	}
}

func TestLoad_AllSettings(t *testing.T) {
	want := config.LLM{
		Model: "m.gguf", ContextSize: 8192, MaxTokens: 512, Threads: 6,
		Temperature: 0.5, TopK: 20, TopP: 0.9, MinP: 0.1, RepeatPenalty: 1.1, Seed: 42,
		SystemPrompt: "簡潔に答えてください。", ChatTemplate: "chatml",
	}

	t.Run("正常系: 設定ファイル", func(t *testing.T) {
		got, err := load(t, `
model: m.gguf
context_size: 8192
max_tokens: 512
threads: 6
temperature: 0.5
top_k: 20
top_p: 0.9
min_p: 0.1
repeat_penalty: 1.1
seed: 42
system_prompt: 簡潔に答えてください。
chat_template: chatml
`, nil)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	})

	t.Run("正常系: 環境変数", func(t *testing.T) {
		got, err := load(t, "", map[string]string{
			"GO_LLAMA_CHAT_MODEL": "m.gguf", "GO_LLAMA_CHAT_CONTEXT_SIZE": "8192", "GO_LLAMA_CHAT_MAX_TOKENS": "512",
			"GO_LLAMA_CHAT_THREADS": "6", "GO_LLAMA_CHAT_TEMPERATURE": "0.5", "GO_LLAMA_CHAT_TOP_K": "20",
			"GO_LLAMA_CHAT_TOP_P": "0.9", "GO_LLAMA_CHAT_MIN_P": "0.1", "GO_LLAMA_CHAT_REPEAT_PENALTY": "1.1",
			"GO_LLAMA_CHAT_SEED": "42", "GO_LLAMA_CHAT_SYSTEM_PROMPT": "簡潔に答えてください。",
			"GO_LLAMA_CHAT_CHAT_TEMPLATE": "chatml",
		})
		require.NoError(t, err)
		assert.Equal(t, want, got)
	})

	t.Run("正常系: フラグ", func(t *testing.T) {
		got, err := load(t, "", nil,
			"-model", "m.gguf", "-context-size", "8192", "-max-tokens", "512", "-threads", "6",
			"-temperature", "0.5", "-top-k", "20", "-top-p", "0.9", "-min-p", "0.1", "-repeat-penalty", "1.1",
			"-seed", "42", "-system-prompt", "簡潔に答えてください。", "-chat-template", "chatml")
		require.NoError(t, err)
		assert.Equal(t, want, got)
	})
}

func TestLoad_ConfigPathFromEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("model: file.gguf\n"), 0o600))

	got, err := load(t, "", map[string]string{"GO_LLAMA_CHAT_CONFIG": path})

	require.NoError(t, err)
	assert.Equal(t, "file.gguf", got.Model)
}

func TestLoad_ExpandsHomeInModelPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	got, err := load(t, "model: ~/models/m.gguf\n", nil)

	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, "models", "m.gguf"), got.Model)
}

func TestLoad_Errors(t *testing.T) {
	tests := []struct {
		name string
		file string
		env  map[string]string
		args []string
		want string
	}{
		{"異常系: 設定ファイルがない", "", nil, []string{"-config", "/nonexistent/config.yaml"}, "/nonexistent/config.yaml"},
		{"異常系: 設定ファイルの項目名の誤り", "model: m.gguf\ntemprature: 1\n", nil, nil, "temprature"},
		{"異常系: 数値ではない環境変数", "model: m.gguf\n", map[string]string{"GO_LLAMA_CHAT_TOP_K": "many"}, nil, "GO_LLAMA_CHAT_TOP_K"},
		{"異常系: コンテキスト長が0", "model: m.gguf\ncontext_size: 0\n", nil, nil, "context-size"},
		{"異常系: 負の最大トークン数", "model: m.gguf\nmax_tokens: -1\n", nil, nil, "max-tokens"},
		{"異常系: 負のスレッド数", "model: m.gguf\nthreads: -1\n", nil, nil, "threads"},
		{"異常系: 負の温度", "model: m.gguf\ntemperature: -0.1\n", nil, nil, "temperature"},
		{"異常系: 温度がNaN", "model: m.gguf\ntemperature: .nan\n", nil, nil, "temperature"},
		{"異常系: 負のtop-k", "model: m.gguf\ntop_k: -1\n", nil, nil, "top-k"},
		{"異常系: 1を超えるtop-p", "model: m.gguf\ntop_p: 1.1\n", nil, nil, "top-p"},
		{"異常系: 1を超えるmin-p", "model: m.gguf\nmin_p: 1.1\n", nil, nil, "min-p"},
		{"異常系: 負の繰り返しペナルティ", "model: m.gguf\nrepeat_penalty: -1\n", nil, nil, "repeat-penalty"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := load(t, tt.file, tt.env, tt.args...)
			assert.ErrorContains(t, err, tt.want)
		})
	}
}

func TestLoad_RejectsValuesTheEngineCannotHold(t *testing.T) {
	for _, name := range []string{"context-size", "seed"} {
		_, err := load(t, "", nil, "-model", "m.gguf", "-"+name, "4294967296")
		assert.ErrorContains(t, err, name)
	}
	got, err := load(t, "", nil, "-model", "m.gguf", "-seed", "4294967295")
	require.NoError(t, err)
	assert.Equal(t, uint(math.MaxUint32), got.Seed)
}
