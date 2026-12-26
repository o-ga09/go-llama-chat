// Package llm はGGUF形式のモデルをプロセス内で実行し、会話の続きを生成する。
//
// 推論にはllama.cppをGoに変換した github.com/goccy/go-llama を使う。cgoも外部プロセスも使わない。
package llm

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	llama "github.com/goccy/go-llama"

	"github.com/o-ga09/go-llama-chat/internal/config"
	"github.com/o-ga09/go-llama-chat/internal/session"
)

// ErrPromptTooLong は、最後の発言だけでもコンテキストに収まらないことを表す。
var ErrPromptTooLong = errors.New("prompt does not fit in the context window")

var errInterrupted = errors.New("generation was interrupted")

const (
	// repeatLastN は繰り返しペナルティの対象にする直近のトークン数。llama.cppの既定値に合わせる。
	repeatLastN       = 64
	interruptInterval = 5 * time.Millisecond
	// yesNoTokens は「いいえ」を1バイト1トークンの語彙で書いても足りる数。
	yesNoTokens = 16
)

// Engine は読み込んだモデルと、その推論コンテキスト。
//
// コンテキストは1つだけ持ち、応答は1つずつ生成する。
type Engine struct {
	cfg         config.LLM
	contextSize int
	inst        *llama.Llama
	model       *llama.Model
	llamaCtx    *llama.Context
	busy        chan struct{} // 容量1。生成中は埋まっている
}

// Open はモデルを読み込む。使い終わったら Close を呼ぶこと。
func Open(cfg config.LLM) (_ *Engine, err error) {
	// エンジンのエラーからは原因が分からないため、先に確かめる。
	if _, err := os.Stat(cfg.Model); err != nil {
		return nil, fmt.Errorf("open model: %w", err)
	}
	inst, err := llama.New()
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, inst.Close())
		}
	}()

	model, err := inst.LoadModel(cfg.Model)
	if err != nil {
		return nil, err
	}
	info, err := model.Info()
	if err != nil {
		return nil, err
	}
	contextSize := int(cfg.ContextSize)
	if info.NCtxTrain > 0 {
		contextSize = min(contextSize, info.NCtxTrain)
	}
	threads := cfg.Threads
	if threads == 0 {
		// 論理CPUをすべて使うと、SMTや高効率コアに足を引っ張られて遅くなる。
		threads = max(1, runtime.NumCPU()/2)
	}
	llamaCtx, err := model.NewContext(llama.ContextParams{NCtx: uint32(contextSize), NThreads: uint32(threads)})
	if err != nil {
		return nil, err
	}

	e := &Engine{
		cfg: cfg, contextSize: contextSize,
		inst: inst, model: model, llamaCtx: llamaCtx,
		busy: make(chan struct{}, 1),
	}
	// テンプレートを使えないモデルは、最初の発言を待たずに起動時に知らせる。
	if _, err := e.render([]session.Message{{Role: session.RoleUser, Content: "test"}}); err != nil {
		return nil, fmt.Errorf("%w (set chat-template, e.g. chatml, to match the model)", err)
	}
	return e, nil
}

// Close はモデルを解放する。生成中の応答は打ち切る。
func (e *Engine) Close() error {
	return e.inst.Close()
}

// ModelName はモデルのファイル名から拡張子を除いたものを返す。
func (e *Engine) ModelName() string {
	return strings.TrimSuffix(filepath.Base(e.cfg.Model), ".gguf")
}

// ContextSize は実際に使うコンテキスト長を返す。
func (e *Engine) ContextSize() int {
	return e.contextSize
}

// Generate は会話の続きを生成し、トークンごとに返す。
// 他の応答を生成している間は、その終了を待つ。
func (e *Engine) Generate(ctx context.Context, messages []session.Message) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		release, err := e.acquire(ctx)
		if err != nil {
			yield("", err)
			return
		}
		defer release()
		prompt, err := e.prompt(messages)
		if err != nil {
			yield("", err)
			return
		}

		// 前の応答の計算結果を消し、会話を最初から計算し直す。
		// CachePromptで共通部分を再利用すると、LFM2系のように状態を途中まで巻き戻せないモデルでは、
		// 残りの部分が消えず、他の会話の内容が応答に混ざる。
		if err := e.llamaCtx.Reset(); err != nil {
			yield("", err)
			return
		}

		genCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		abandoned := false
		stopWatching := e.interruptWhenDone(genCtx)
		result, err := e.llamaCtx.Stream(prompt, e.params(), func(piece string) {
			// 中断が効くまでの間に、続きのトークンが届くことがある。
			if abandoned {
				return
			}
			if !yield(piece, nil) {
				abandoned = true
				cancel()
			}
		})
		stopWatching()

		switch {
		case abandoned:
		case err != nil:
			yield("", err)
		case result.Interrupted && ctx.Err() != nil:
			yield("", ctx.Err())
		case result.Interrupted:
			yield("", errInterrupted)
		case result.Reason == llama.StopLength:
			slog.Warn("reply was cut off at the token limit",
				"prompt_tokens", result.NPrompt, "reply_tokens", result.NDecoded, "context_size", e.contextSize)
		}
	}
}

// acquire は他の生成が終わるのを待ち、コンテキストを占有する。使い終わったら release を呼ぶこと。
func (e *Engine) acquire(ctx context.Context) (release func(), err error) {
	select {
	case e.busy <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		<-e.busy
		return nil, err
	}
	return func() { <-e.busy }, nil
}

// yesNoGrammar は、小さなモデルが質問に答え始めたり前置きを付けたりしないように、出力を2通りに限る。
const yesNoGrammar = `root ::= "はい" | "いいえ"`

// AskYesNo は「はい」か「いいえ」で答えられる質問をする。会話の履歴や設定したシステムプロンプトは使わない。
func (e *Engine) AskYesNo(ctx context.Context, question string) (bool, error) {
	release, err := e.acquire(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	prompt, err := e.model.ApplyChatTemplate(
		[]llama.Message{{Role: string(session.RoleUser), Content: question}}, e.cfg.ChatTemplate, true)
	if err != nil {
		return false, err
	}
	if tokens, err := e.model.Tokenize(prompt, true, true); err != nil {
		return false, err
	} else if len(tokens) > e.contextSize-yesNoTokens {
		return false, ErrPromptTooLong
	}
	if err := e.llamaCtx.Reset(); err != nil {
		return false, err
	}
	stopWatching := e.interruptWhenDone(ctx)
	var answer strings.Builder
	_, err = e.llamaCtx.Stream(prompt, llama.Params{NPredict: yesNoTokens, Grammar: yesNoGrammar},
		func(piece string) { answer.WriteString(piece) })
	stopWatching()
	if err := errors.Join(err, ctx.Err()); err != nil {
		return false, err
	}
	return answer.String() == "はい", nil
}

// interruptWhenDone は、ctxが終了したら生成を中断する。生成が終わったら stop を呼ぶこと。
func (e *Engine) interruptWhenDone(ctx context.Context) (stop func()) {
	finished := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		select {
		case <-finished:
			return
		case <-ctx.Done():
		}
		// 中断の指示は生成の開始時に消されるため、開始の直前に届いた場合に備えて繰り返す。
		ticker := time.NewTicker(interruptInterval)
		defer ticker.Stop()
		for {
			_ = e.llamaCtx.Interrupt() // 失敗するのは、すでに閉じられている場合だけ
			select {
			case <-finished:
				return
			case <-ticker.C:
			}
		}
	})
	return func() {
		close(finished)
		wg.Wait() // 次の生成を誤って中断しないように、終了を待つ
	}
}

func (e *Engine) params() llama.Params {
	seed := uint32(e.cfg.Seed)
	if seed == 0 {
		seed = rand.Uint32()
	}
	return llama.Params{
		NPredict:      e.cfg.MaxTokens,
		Temperature:   float32(e.cfg.Temperature),
		TopK:          e.cfg.TopK,
		TopP:          float32(e.cfg.TopP),
		MinP:          float32(e.cfg.MinP),
		RepeatPenalty: float32(e.cfg.RepeatPenalty),
		RepeatLastN:   repeatLastN,
		Seed:          seed,
	}
}

// prompt は会話をモデルに渡す文字列にする。コンテキストに収まらない場合は、古い発言から除く。
func (e *Engine) prompt(messages []session.Message) (string, error) {
	// 応答のための余地を残す。
	reserved := e.contextSize / 4
	if e.cfg.MaxTokens > 0 {
		reserved = min(reserved, e.cfg.MaxTokens)
	}
	limit := e.contextSize - reserved

	// 多くのチャットテンプレートは、ユーザーの発言から始まることを前提にしている。
	var starts []int
	for i, m := range messages {
		if m.Role == session.RoleUser {
			starts = append(starts, i)
		}
	}
	// 履歴が長いほどトークン数も増えるので、収まる中で最も古い開始位置を二分探索する。
	var (
		prompt    string
		searchErr error
	)
	found := sort.Search(len(starts), func(i int) bool {
		if searchErr != nil {
			return true
		}
		candidate, err := e.render(messages[starts[i]:])
		if err != nil {
			searchErr = err
			return true
		}
		tokens, err := e.model.Tokenize(candidate, true, true)
		if err != nil {
			searchErr = err
			return true
		}
		if len(tokens) > limit {
			return false
		}
		prompt = candidate
		return true
	})
	if searchErr != nil {
		return "", searchErr
	}
	if found == len(starts) {
		return "", ErrPromptTooLong
	}
	return prompt, nil
}

// render はチャットテンプレートを適用する。
func (e *Engine) render(messages []session.Message) (string, error) {
	turns := make([]llama.Message, 0, len(messages)+1)
	if e.cfg.SystemPrompt != "" {
		turns = append(turns, llama.Message{Role: "system", Content: e.cfg.SystemPrompt})
	}
	for _, m := range messages {
		turns = append(turns, llama.Message{Role: string(m.Role), Content: contentOf(m)})
	}
	return e.model.ApplyChatTemplate(turns, e.cfg.ChatTemplate, true)
}

// contentOf はモデルに渡す本文を作る。
// エンジンはテキストしか受け取れないため、添付はファイル名だけを伝え、中身を読んだふりをさせない。
func contentOf(m session.Message) string {
	if len(m.Attachments) == 0 {
		return m.Content
	}
	names := make([]string, 0, len(m.Attachments))
	for _, a := range m.Attachments {
		names = append(names, a.Name)
	}
	note := "（添付ファイル: " + strings.Join(names, "、") + "。中身は読み取れません）"
	if strings.TrimSpace(m.Content) == "" {
		return note
	}
	return note + "\n\n" + m.Content
}
