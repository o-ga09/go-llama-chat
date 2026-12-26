package claude

import (
	"context"
	"fmt"
	"regexp"

	"github.com/o-ga09/go-llama-chat/internal/session"
)

const (
	reasonAttachments = "添付ファイルの中身を読む必要がありますが、手元のモデルにはファイル名しか伝わりません。"
	reasonWork        = "ファイルの作成やプログラムの実行、Webでの調べものが必要そうです。手元のモデルは文章で答えることしかできません。"
)

// Questioner は「はい」か「いいえ」で答える手元のモデル。
type Questioner interface {
	AskYesNo(ctx context.Context, question string) (bool, error)
}

var (
	// workHint は、文章を返すだけでは済まない依頼によく現れる言葉。
	workHint = regexp.MustCompile(`(?i)https?://|ファイル|保存|書き出|出力|実行|動か|動く|確かめ|変換|抜き出|集計|グラフ|チャート|レポート|スライド|リサイズ|調べ|検索|最新|ダウンロード|取得|クローン|リポジトリ|ビルド|テスト|ベンチマーク|csv|json|pdf|png|excel|xlsx|powerpoint|pptx`)
	// webHint は、質問の形でも手元のモデルでは答えられない依頼の言葉。
	webHint = regexp.MustCompile(`(?i)https?://|調べて|検索して|今日の|最新の`)
	// questionHint は、知識で答える質問によく現れる言葉。
	questionHint = regexp.MustCompile(`教えて|説明して|とは|違い|コツ|方法|仕組み|[?？]\s*$`)
)

const workQuestion = `次の依頼に応えるには、コンピューターの操作（ファイルの作成・変換、プログラムの実行、Webでの調べもの）が必要ですか。
文章を返すだけで済むなら「いいえ」、操作が必要なら「はい」と答えてください。

依頼: %s`

// Judge は、発言への応答をClaudeに任せるべきかを判定し、任せるならその理由を返す。
//
// 小さなモデルは、ただの質問も「操作が必要」と答えがちで、単独では当てにならない。
// 言葉で候補を絞り、残ったものだけをモデルに尋ねる。候補でない発言では、応答は遅くならない。
func Judge(ctx context.Context, model Questioner, message session.Message) (reason string, err error) {
	if len(message.Attachments) > 0 {
		return reasonAttachments, nil
	}
	if !needsWork(message.Content) {
		return "", nil
	}
	yes, err := model.AskYesNo(ctx, fmt.Sprintf(workQuestion, message.Content))
	if err != nil || !yes {
		return "", err
	}
	return reasonWork, nil
}

func needsWork(request string) bool {
	return workHint.MatchString(request) && (webHint.MatchString(request) || !questionHint.MatchString(request))
}
