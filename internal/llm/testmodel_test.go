package llm

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

const (
	bosToken       = 1
	eosToken       = 2
	firstByteToken = 3
)

// testModel は、決まった文字列だけを生成する極小のGGUFモデル。
//
// 本物のモデルをダウンロードせずに推論エンジンを通して検証するために使う。
// 語彙は1バイト1トークンで、直前のトークンだけから次のトークンが決まるように重みを置く。
// チャットテンプレートchatmlのプロンプトは改行で終わるため、改行の次にreplyの先頭が続く。
// そのため、replyに同じバイトを2回以上含めたり、改行を含めたりはできない。
type testModel struct {
	reply    string
	loop     bool // 終了せずにreplyを繰り返す
	template string
	ctxTrain uint32
}

func (m testModel) write(t *testing.T) string {
	t.Helper()
	tokens := []string{"<unk>", "<s>", "</s>"}
	types := []int32{2, 3, 3} // unknown, control, control
	for b := range 256 {
		tokens = append(tokens, fmt.Sprintf("<0x%02X>", b))
		types = append(types, 6) // byte
	}
	for len(tokens)%8 != 0 {
		tokens = append(tokens, fmt.Sprintf("<unused%d>", len(tokens)))
		types = append(types, 5) // unused
	}
	n := len(tokens)

	// 埋め込みは単位行列で、注意機構とFFNは0なので、出力層の行列がそのまま遷移表になる。
	embedding, output := make([]float32, n*n), make([]float32, n*n)
	for i := range n {
		embedding[i*n+i] = 1
	}
	link := func(from, to int) { output[to*n+from] = 1 }
	first, last := firstByteToken+int(m.reply[0]), firstByteToken+int('\n')
	for _, b := range []byte(m.reply) {
		link(last, firstByteToken+int(b))
		last = firstByteToken + int(b)
	}
	if m.loop {
		link(last, first)
	} else {
		link(last, eosToken)
	}
	ones := make([]float32, n)
	for i := range ones {
		ones[i] = 1
	}

	const ffn = 8
	size := uint64(n)
	zeros := make([]float32, n*n)
	path := filepath.Join(t.TempDir(), "tiny-test.gguf")
	metadata := []ggufValue{
		{"general.architecture", "llama"},
		{"llama.context_length", m.ctxTrain},
		{"llama.embedding_length", uint32(n)},
		{"llama.block_count", uint32(1)},
		{"llama.feed_forward_length", uint32(ffn)},
		{"llama.attention.head_count", uint32(4)},
		{"llama.attention.layer_norm_rms_epsilon", float32(1e-5)},
		{"tokenizer.ggml.model", "llama"},
		{"tokenizer.ggml.tokens", tokens},
		{"tokenizer.ggml.scores", make([]float32, n)},
		{"tokenizer.ggml.token_type", types},
		{"tokenizer.ggml.bos_token_id", uint32(bosToken)},
		{"tokenizer.ggml.eos_token_id", uint32(eosToken)},
	}
	if m.template != "" {
		metadata = append(metadata, ggufValue{"tokenizer.chat_template", m.template})
	}
	writeGGUF(t, path, metadata, []ggufTensor{
		{"token_embd.weight", []uint64{size, size}, embedding},
		{"output_norm.weight", []uint64{size}, ones},
		{"output.weight", []uint64{size, size}, output},
		{"blk.0.attn_norm.weight", []uint64{size}, ones},
		{"blk.0.attn_q.weight", []uint64{size, size}, zeros},
		{"blk.0.attn_k.weight", []uint64{size, size}, zeros},
		{"blk.0.attn_v.weight", []uint64{size, size}, zeros},
		{"blk.0.attn_output.weight", []uint64{size, size}, zeros},
		{"blk.0.ffn_norm.weight", []uint64{size}, ones},
		{"blk.0.ffn_gate.weight", []uint64{size, ffn}, zeros[:n*ffn]},
		{"blk.0.ffn_down.weight", []uint64{ffn, size}, zeros[:n*ffn]},
		{"blk.0.ffn_up.weight", []uint64{size, ffn}, zeros[:n*ffn]},
	})
	return path
}

type ggufValue struct {
	key   string
	value any
}

type ggufTensor struct {
	name string
	dims []uint64
	data []float32
}

// writeGGUF はGGUF v3のファイルを書く。
// https://github.com/ggml-org/ggml/blob/master/docs/gguf.md
func writeGGUF(t *testing.T, path string, metadata []ggufValue, tensors []ggufTensor) {
	t.Helper()
	const (
		typeUint32, typeInt32, typeFloat32, typeString, typeArray = uint32(4), uint32(5), uint32(6), uint32(8), uint32(9)

		tensorF32 = uint32(0)
		alignment = 32
	)
	var buf bytes.Buffer
	put := func(values ...any) {
		for _, v := range values {
			if s, ok := v.(string); ok {
				require.NoError(t, binary.Write(&buf, binary.LittleEndian, uint64(len(s))))
				buf.WriteString(s)
				continue
			}
			require.NoError(t, binary.Write(&buf, binary.LittleEndian, v))
		}
	}

	buf.WriteString("GGUF")
	put(uint32(3), uint64(len(tensors)), uint64(len(metadata)))
	for _, m := range metadata {
		put(m.key)
		switch v := m.value.(type) {
		case uint32:
			put(typeUint32, v)
		case float32:
			put(typeFloat32, v)
		case string:
			put(typeString, v)
		case []int32:
			put(typeArray, typeInt32, uint64(len(v)), v)
		case []float32:
			put(typeArray, typeFloat32, uint64(len(v)), v)
		case []string:
			put(typeArray, typeString, uint64(len(v)))
			for _, s := range v {
				put(s)
			}
		default:
			require.Failf(t, "unsupported metadata type", "%s: %T", m.key, v)
		}
	}
	align := func(n int) int { return (n + alignment - 1) / alignment * alignment }
	offset := 0
	for _, tensor := range tensors {
		put(tensor.name, uint32(len(tensor.dims)), tensor.dims, tensorF32, uint64(offset))
		offset += align(4 * len(tensor.data))
	}
	for _, tensor := range tensors {
		buf.Write(make([]byte, align(buf.Len())-buf.Len()))
		put(tensor.data)
	}
	require.NoError(t, os.WriteFile(path, buf.Bytes(), 0o600))
}
