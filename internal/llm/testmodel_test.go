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

	triggeredReply = '!'
)

// testModel は、決まった文字列だけを生成する極小のGGUFモデル。
//
// 本物のモデルをダウンロードせずに推論エンジンを通して検証するために使う。
// 語彙は1バイト1トークンで、直前のトークンだけから次のトークンが決まるように重みを置く。
// チャットテンプレートchatmlのプロンプトは改行で終わるため、改行の次にreplyの先頭が続く。
// そのため、replyに同じバイトを2回以上含めたり、改行を含めたりはできない。
type testModel struct {
	reply string
	loop  bool // 終了せずにreplyを繰り返す
	// trigger を設定すると、会話のどこかにこの文字がある間は、replyの代わりにtriggeredReplyを
	// 生成し続ける。計算結果を途中まで巻き戻せない、LFM2系の構造（畳み込みと注意機構の混成）になる。
	trigger  byte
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

	const ffn, heads = 8, 4
	size := uint64(n)
	zeros := make([]float32, n*n)
	path := filepath.Join(t.TempDir(), "tiny-test.gguf")
	arch, blocks := "llama", uint32(1)
	if m.trigger != 0 {
		arch, blocks = "lfm2", 2
	}
	metadata := []ggufValue{
		{"general.architecture", arch},
		{arch + ".context_length", m.ctxTrain},
		{arch + ".embedding_length", uint32(n)},
		{arch + ".block_count", blocks},
		{arch + ".feed_forward_length", uint32(ffn)},
		{arch + ".attention.head_count", uint32(heads)},
		{arch + ".attention.layer_norm_rms_epsilon", float32(1e-5)},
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
	// block は、残差接続に何も足さないブロックに共通するテンソルを返す。
	block := func(i int) []ggufTensor {
		name := func(s string) string { return fmt.Sprintf("blk.%d.%s.weight", i, s) }
		return []ggufTensor{
			{name("attn_norm"), []uint64{size}, ones},
			{name("ffn_norm"), []uint64{size}, ones},
			{name("ffn_gate"), []uint64{size, ffn}, zeros[:n*ffn]},
			{name("ffn_down"), []uint64{ffn, size}, zeros[:n*ffn]},
			{name("ffn_up"), []uint64{size, ffn}, zeros[:n*ffn]},
		}
	}
	tensors := []ggufTensor{
		{"token_embd.weight", []uint64{size, size}, embedding},
		{"output.weight", []uint64{size, size}, output},
	}
	tensors = append(tensors, block(0)...)
	if m.trigger == 0 {
		tensors = append(tensors,
			ggufTensor{"output_norm.weight", []uint64{size}, ones},
			ggufTensor{"blk.0.attn_q.weight", []uint64{size, size}, zeros},
			ggufTensor{"blk.0.attn_k.weight", []uint64{size, size}, zeros},
			ggufTensor{"blk.0.attn_v.weight", []uint64{size, size}, zeros},
			ggufTensor{"blk.0.attn_output.weight", []uint64{size, size}, zeros},
		)
	} else {
		// QとKが0の注意機構は、会話全体の平均を取る。triggerがあれば、未使用の次元seenに値が立つ。
		seen := n - 1
		value := make([]float32, n*n)
		value[seen*n+firstByteToken+int(m.trigger)] = 100
		output[(firstByteToken+triggeredReply)*n+seen] = 1

		const convWidth = 3
		metadata = append(metadata,
			ggufValue{"lfm2.vocab_size", uint32(n)},
			ggufValue{"lfm2.shortconv.l_cache", uint32(convWidth)},
			ggufValue{"lfm2.attention.head_count_kv", []int32{0, heads}}, // 0は畳み込みのブロック
		)
		tensors = append(tensors, block(1)...)
		tensors = append(tensors,
			ggufTensor{"token_embd_norm.weight", []uint64{size}, ones},
			ggufTensor{"blk.0.shortconv.conv.weight", []uint64{convWidth, size}, zeros[:convWidth*n]},
			ggufTensor{"blk.0.shortconv.in_proj.weight", []uint64{size, 3 * size}, make([]float32, 3*n*n)},
			ggufTensor{"blk.0.shortconv.out_proj.weight", []uint64{size, size}, zeros},
			ggufTensor{"blk.1.attn_q.weight", []uint64{size, size}, zeros},
			ggufTensor{"blk.1.attn_k.weight", []uint64{size, size}, zeros},
			ggufTensor{"blk.1.attn_v.weight", []uint64{size, size}, value},
			ggufTensor{"blk.1.attn_output.weight", []uint64{size, size}, embedding},
			ggufTensor{"blk.1.attn_q_norm.weight", []uint64{size / heads}, ones[:n/heads]},
			ggufTensor{"blk.1.attn_k_norm.weight", []uint64{size / heads}, ones[:n/heads]},
		)
	}
	writeGGUF(t, path, metadata, tensors)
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
