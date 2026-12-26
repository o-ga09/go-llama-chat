// Package config はLLMの設定を、設定ファイル・環境変数・CLIフラグから読み込む。
package config

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	envPrefix      = "GO_LLAMA_CHAT_"
	configFileFlag = "config"
)

// LLM はモデルと生成の設定。
type LLM struct {
	// Model はGGUFファイルのパス。
	Model string `yaml:"model"`
	// ContextSize は会話の履歴と応答を合わせたトークン数の上限。
	ContextSize uint `yaml:"context_size"`
	// MaxTokens は1回の応答の最大トークン数。0ならコンテキストが埋まるまで続ける。
	MaxTokens int `yaml:"max_tokens"`
	// Threads は推論に使うスレッド数。0ならCPU数から決める。
	Threads int `yaml:"threads"`
	// Temperature は0なら常に最も確率の高いトークンを選ぶ。
	Temperature float64 `yaml:"temperature"`
	// TopK、TopP、MinP、RepeatPenalty は0なら使わない。
	TopK          int     `yaml:"top_k"`
	TopP          float64 `yaml:"top_p"`
	MinP          float64 `yaml:"min_p"`
	RepeatPenalty float64 `yaml:"repeat_penalty"`
	// Seed は0なら応答のたびに変える。
	Seed uint `yaml:"seed"`
	// SystemPrompt は会話の先頭に付ける指示。
	SystemPrompt string `yaml:"system_prompt"`
	// ChatTemplate はモデルに埋め込まれたチャットテンプレートの代わりに使う、
	// llama.cppのテンプレート名（chatmlなど）またはテンプレート本体。
	ChatTemplate string `yaml:"chat_template"`
}

// サンプリングの既定値はllama.cppに合わせる。
func defaultLLM() LLM {
	return LLM{ContextSize: 4096, Temperature: 0.8, TopK: 40, TopP: 0.95, MinP: 0.05}
}

// Loader はフラグの解析後に設定を組み立てる。
type Loader struct {
	fs    *flag.FlagSet
	cfg   LLM
	path  string
	names []string
}

// BindLLM はLLMの設定をフラグとしてfsに登録する。fsを解析した後に Load を呼ぶこと。
//
// どのフラグにも、対応する環境変数がある（例: -context-size は GO_LLAMA_CHAT_CONTEXT_SIZE）。
func BindLLM(fs *flag.FlagSet) *Loader {
	l := &Loader{fs: fs, cfg: defaultLLM()}
	c := &l.cfg
	bind(l, fs.StringVar, &l.path, configFileFlag, "YAML file with LLM settings")
	bind(l, fs.StringVar, &c.Model, "model", "path to a GGUF model file (required)")
	bind(l, fs.UintVar, &c.ContextSize, "context-size", "context window in tokens, capped at what the model was trained with")
	bind(l, fs.IntVar, &c.MaxTokens, "max-tokens", "maximum tokens per reply; 0 means until the context is full")
	bind(l, fs.IntVar, &c.Threads, "threads", "inference threads; 0 means choose from the number of CPUs")
	bind(l, fs.Float64Var, &c.Temperature, "temperature", "sampling temperature; 0 means greedy")
	bind(l, fs.IntVar, &c.TopK, "top-k", "top-k sampling; 0 disables it")
	bind(l, fs.Float64Var, &c.TopP, "top-p", "top-p sampling; 0 disables it")
	bind(l, fs.Float64Var, &c.MinP, "min-p", "min-p sampling; 0 disables it")
	bind(l, fs.Float64Var, &c.RepeatPenalty, "repeat-penalty", "repetition penalty; 0 disables it")
	bind(l, fs.UintVar, &c.Seed, "seed", "sampling seed; 0 means a different one for every reply")
	bind(l, fs.StringVar, &c.SystemPrompt, "system-prompt", "instruction placed before the conversation")
	bind(l, fs.StringVar, &c.ChatTemplate, "chat-template", "template that replaces the model's own, by name (e.g. chatml) or source")
	return l
}

// bind は現在の値を既定値としてフラグを登録する。
func bind[T any](l *Loader, register func(p *T, name string, value T, usage string), p *T, name, usage string) {
	register(p, name, *p, usage+" (env: "+envName(name)+")")
	l.names = append(l.names, name)
}

func envName(flagName string) string {
	return envPrefix + strings.ToUpper(strings.ReplaceAll(flagName, "-", "_"))
}

// Load は既定値、設定ファイル、環境変数、フラグの順に上書きし、検証した設定を返す。
// lookupEnv には os.LookupEnv を渡す。
func (l *Loader) Load(lookupEnv func(string) (string, bool)) (LLM, error) {
	// フラグの値はすでにcfgへ入っているため、控えておき、最後にもう一度適用する。
	flags := map[string]string{}
	l.fs.Visit(func(f *flag.Flag) { flags[f.Name] = f.Value.String() })

	env := map[string]string{}
	for _, name := range l.names {
		if v, ok := lookupEnv(envName(name)); ok && v != "" {
			env[name] = v
		}
	}
	if _, ok := flags[configFileFlag]; !ok {
		l.path = env[configFileFlag]
	}
	if l.path != "" {
		if err := readFile(l.path, &l.cfg); err != nil {
			return LLM{}, err
		}
	}
	for _, name := range l.names {
		if v, ok := flags[name]; ok {
			if err := l.fs.Set(name, v); err != nil {
				return LLM{}, fmt.Errorf("-%s: %w", name, err)
			}
			continue
		}
		if v, ok := env[name]; ok {
			if err := l.fs.Set(name, v); err != nil {
				return LLM{}, fmt.Errorf("%s: %w", envName(name), err)
			}
		}
	}

	// 設定ファイルと環境変数の「~」はシェルが展開しない。
	if rest, ok := strings.CutPrefix(l.cfg.Model, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return LLM{}, fmt.Errorf("resolve model path: %w", err)
		}
		l.cfg.Model = filepath.Join(home, rest)
	}
	if err := l.cfg.validate(); err != nil {
		return LLM{}, err
	}
	return l.cfg, nil
}

func readFile(path string, cfg *LLM) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read config file: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true) // 項目名の誤りを黙って無視しない
	if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("parse config file %s: %w", path, err)
	}
	return nil
}

func (c LLM) validate() error {
	if c.Model == "" {
		return fmt.Errorf("model is required: set -model, %s, or model in the config file", envName("model"))
	}
	// NaNはどの比較でも偽になるため、範囲内であることを確かめる。
	checks := []struct {
		name string
		ok   bool
		want string
	}{
		{"context-size", c.ContextSize >= 1 && c.ContextSize <= math.MaxUint32, "between 1 and 4294967295"},
		{"max-tokens", c.MaxTokens >= 0, "0 or more"},
		{"threads", c.Threads >= 0, "0 or more"},
		{"temperature", c.Temperature >= 0 && c.Temperature <= math.MaxFloat32, "0 or more"},
		{"top-k", c.TopK >= 0, "0 or more"},
		{"top-p", c.TopP >= 0 && c.TopP <= 1, "between 0 and 1"},
		{"min-p", c.MinP >= 0 && c.MinP <= 1, "between 0 and 1"},
		{"repeat-penalty", c.RepeatPenalty >= 0 && c.RepeatPenalty <= math.MaxFloat32, "0 or more"},
		{"seed", c.Seed <= math.MaxUint32, "between 0 and 4294967295"},
	}
	for _, check := range checks {
		if !check.ok {
			return fmt.Errorf("%s must be %s", check.name, check.want)
		}
	}
	return nil
}
