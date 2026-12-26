# go-llama-chat

ローカルのLLMと会話するアプリケーション。

> [!NOTE]
> LLM実行コア（[#1](https://github.com/o-ga09/go-llama-chat/issues/1)）は未実装です。現在は、入力をそのまま引用して返す開発用スタブが応答します。

## 起動

Go 1.27以上とNode.js、pnpmが必要です。

```sh
(cd web && pnpm install && pnpm build)
go run ./cmd/server -vault ~/path/to/vault
```

http://127.0.0.1:8080 を開きます。

| フラグ | 環境変数 | 既定値 | 説明 |
| --- | --- | --- | --- |
| `-vault` | `GO_LLAMA_CHAT_VAULT` | なし（必須） | 会話履歴を保存するVaultのルート |
| `-addr` | なし | `127.0.0.1:8080` | 待ち受けアドレス。認証がないため、外部には公開しないでください |
| `-google-client-id` | `GO_LLAMA_CHAT_GOOGLE_CLIENT_ID` | なし | Googleアカウントの名前とアイコンを使う場合だけ設定します |

## 会話履歴

1つの会話につき、Vaultの `chats/` に2つのファイルを保存します。

- `<id>.json`: 正本。1会話が1ドキュメントで完結します
- `<id>.md`: Obsidianでの閲覧用。保存のたびにJSONから作り直すため、編集しても反映されません

保存先は `internal/session` の `Repository` インターフェースで差し替えられます。

## アイコン

サイドバー下部のユーザーを押し、「設定」からユーザーとエージェントのアイコンを変更できます。設定はVaultの `.go-llama-chat/profile.json` に保存します。

- ユーザー: Googleアカウント、設定した画像、既定のアイコンの順に使います
- エージェント: 設定した画像、既定のアイコンの順に使います

### Googleアカウントの名前とアイコンを使う

1. [Google Cloudコンソール](https://console.cloud.google.com/apis/credentials)で、種類が「ウェブ アプリケーション」のOAuthクライアントIDを作ります。「承認済みの JavaScript 生成元」には `http://localhost` と `http://localhost:8080` を登録します
2. クライアントIDを `-google-client-id` に指定して起動します。クライアントシークレットは不要です
3. http://localhost:8080 を開き、設定画面の「Google でログイン」を押します

名前とアイコンの表示にだけ使います。アクセスは制限されません。

## 開発

UIをバイナリに埋め込むため、`web/dist` がないと `cmd/server` はコンパイルできません。先に「起動」の手順でUIを一度ビルドしてください。

```sh
go run ./cmd/server -vault ~/path/to/vault  # APIサーバー
cd web && pnpm dev                          # http://localhost:5173 （/api は8080番へ中継）
```

画面だけを開発するときは、Goのサーバーなしで動かせます。サンプルの会話が入っており、変更は再読み込みで元に戻ります。

```sh
cd web && pnpm dev:mock
```

```sh
go test -race ./... && golangci-lint run ./...
cd web && pnpm test && pnpm typecheck && pnpm lint && pnpm format:check
```

画面の見た目は `web/src/components/ui` に定義します。`web/src/screens` などの画面コンポーネントには `className` を書きません（oxlintで検査しています）。

Webのテストと `pnpm dev:mock` では、APIを[MSW](https://mswjs.io/)で再現します（`web/src/mocks`）。APIを変えたら、こちらも合わせてください。ハンドラーのないリクエストがあると、テストは失敗します。
