# go-llama-chat

ローカルのLLMと会話するアプリケーション。

[goccy/go-llama](https://github.com/goccy/go-llama)（llama.cppをGoに変換したもの）で、モデルをプロセス内で実行します。cgoや外部のサーバーは使いません。手元のモデルの手に余る依頼は、[Claudeに任せる](#claudeへの委任)こともできます。

## 起動

Go 1.27以上とNode.js、pnpm、GGUF形式のモデルが必要です。モデルは自動でダウンロードしないため、使いたいものを用意してください。

```sh
(cd web && pnpm install && pnpm build)
go run ./cmd/server -vault ~/path/to/vault -model ~/path/to/model.gguf
```

http://127.0.0.1:8080 を開きます。

| フラグ | 環境変数 | 既定値 | 説明 |
| --- | --- | --- | --- |
| `-vault` | `GO_LLAMA_CHAT_VAULT` | なし（必須） | 会話履歴を保存するVaultのルート |
| `-addr` | なし | `127.0.0.1:8080` | 待ち受けアドレス。認証がないため、外部には公開しないでください |
| `-repo-store` | `GO_LLAMA_CHAT_REPO_STORE` | なし | GitHubから取得したリポジトリを保存しておくフォルダー（[リポジトリ](#リポジトリ)） |
| `-google-client-id` | `GO_LLAMA_CHAT_GOOGLE_CLIENT_ID` | なし | Googleアカウントの名前とアイコンを使う場合だけ設定します |

## モデルと生成の設定

設定ファイル、環境変数、フラグのどれでも指定できます。同じ項目を複数の方法で指定した場合は、フラグ、環境変数、設定ファイル、既定値の順に優先します。

| 設定ファイル | フラグ | 既定値 | 説明 |
| --- | --- | --- | --- |
| `model` | `-model` | なし（必須） | GGUFファイルのパス |
| `context_size` | `-context-size` | `4096` | 履歴と応答を合わせたトークン数の上限。モデルの学習時の長さを超える分は切り詰めます |
| `max_tokens` | `-max-tokens` | `0` | 1回の応答の最大トークン数。`0` ならコンテキストが埋まるまで続けます |
| `threads` | `-threads` | `0` | 推論に使うスレッド数。`0` なら論理CPU数の半分です |
| `temperature` | `-temperature` | `0.8` | `0` なら常に最も確率の高いトークンを選びます |
| `top_k` | `-top-k` | `40` | `0` なら使いません |
| `top_p` | `-top-p` | `0.95` | `0` なら使いません |
| `min_p` | `-min-p` | `0.05` | `0` なら使いません |
| `repeat_penalty` | `-repeat-penalty` | `0` | 繰り返しを抑える強さ。`0` なら使いません |
| `seed` | `-seed` | `0` | 乱数のシード。`0` なら応答のたびに変えます |
| `system_prompt` | `-system-prompt` | なし | 会話の先頭に付ける指示 |
| `chat_template` | `-chat-template` | なし | モデルに埋め込まれたチャットテンプレートの代わりに使う、llama.cppのテンプレート名またはテンプレート本体 |

環境変数の名前は、フラグ名を大文字にして `GO_LLAMA_CHAT_` を付けたものです（例: `-context-size` は `GO_LLAMA_CHAT_CONTEXT_SIZE`）。

設定ファイルはYAMLで書き、`-config` または `GO_LLAMA_CHAT_CONFIG` で指定します。

```yaml
model: ~/models/model.gguf
context_size: 8192
temperature: 0.7
system_prompt: |
  日本語で簡潔に答えてください。
```

- 会話がコンテキストに収まらなくなると、古い発言から順にモデルへ渡さなくなります。保存した履歴は消えません
- 応答は1つずつ生成します。複数の会話で同時に送信すると、後の応答は前の応答が終わるまで待ちます
- 起動時に `unsupported template` や `model has no chat template` と表示されるモデルでは、`chat_template` にモデルの形式に合うもの（`chatml` など）を指定してください

## 会話履歴

1つの会話につき、Vaultの `chats/` に2つのファイルを保存します。

- `<id>.json`: 正本。1会話が1ドキュメントで完結します
- `<id>.md`: Obsidianでの閲覧用。保存のたびにJSONから作り直すため、編集しても反映されません

添付したファイルは `chats/attachments/<id>/` に保存し、ノートから埋め込みで参照します。

保存先は `internal/session` の `Repository`（会話）と `AttachmentStore`（添付ファイル）のインターフェースで差し替えられます。

## ファイルの添付

画像・動画・音声・PDFなどを発言に添えられます。クリップのボタンで選ぶか、入力欄へのドラッグ&ドロップか貼り付けで追加します。

- **手元のモデルに伝わるのはファイル名だけです。** go-llamaがテキストしか受け取れないため、中身は読み取れません。中身を使う依頼は、[Claudeに任せられます](#claudeへの委任)
- 1ファイルの上限は200MBです
- 画像・動画・音声は会話の中に小さく表示します。画像は押すと元の大きさで開きます。それ以外と、ブラウザが対応していない形式（HEICなど）は、ファイル名のリンクになります
- PDFと一般的な形式の画像・動画は、リンクから新しいタブで開きます。HTMLやSVGなどは、スクリプトを実行させないためにダウンロードになります

## Claudeへの委任

ファイルを読む、プログラムを動かす、Webで調べるといった、手元のモデルにはできない依頼を[Claude Code](https://code.claude.com/)に任せます。

### 準備

サイドバー下部のユーザーを押し、「設定」の「Claudeへの委任」で次の2つをします。

1. 「ダウンロード」を押す。Linux、Claude Code、よく使う道具を取得します（通信は約450MB、保存には約1.3GB使います）
   Linuxで動かしていて `claude` がすでに入っていれば、それを使い、残りだけを取得します（通信は約300MB）。Macの `claude` はVMの中で動かないため、専用のものを取得します
2. 「Claudeにログイン」を押す。Claude Codeの `/login` と同じ画面がブラウザで開きます。普段の `claude` コマンドのログインとは別に扱います

### いつ任せるか

- **宛先でClaudeを選んだとき**: いつもClaudeが答えます
- **手元のモデルでは難しいとき**: 添付があるか、作業が必要な依頼だと手元のモデルが判断すると、Claudeに任せます。この判断は控えめで、見落とすことがあります。そのときは宛先でClaudeを選んでください

確認の仕方は、Claude Codeの権限モードと同じ名前で選べます。選ぶまでは、普段のClaude Codeの設定（`~/.claude/settings.json` の `permissions.defaultMode`）に従います。

| 確認の仕方 | 任せる前 | 作業環境の外に働きかける前 |
| --- | --- | --- |
| 確認する | 尋ねる。送るものも選べる | 新しい相手への接続、MCPのツール、GitHubへの書き込みを、それぞれ尋ねる |
| Auto | 尋ねない | 尋ねない。危険な操作は、Claude Codeの自動判定が止める |
| Bypass Permissions | 尋ねない | 尋ねない |

**AutoとBypass Permissionsでは、手元のモデル宛ての発言も、確認なしでAnthropicに送られることがあります。** 手元だけで完結させたいときは、設定で「手元のモデルでは難しいとき、Claudeに任せる」を外してください。

### 普段の環境から引き継ぐもの

作業は隔離したLinuxの中で行いますが、普段のClaude Codeに近い環境を用意します。

| 普段の環境 | 作業環境での扱い |
| --- | --- |
| `CLAUDE.md`、スキル、エージェント、コマンド、プラグイン | `~/.claude` から写します。元のファイルは変わりません |
| `settings.json` | 権限のルール、モデル、プラグインの設定だけを写します。フック、ステータスライン、環境変数は写しません |
| `~/.claude.json` のMCPサーバー | このパソコンで動かし、ツールだけを中継します。トークンは作業環境に渡しません。OAuthでのログインが必要なものは使えません |
| `gh` と `git` のGitHubへのログイン | 通信が作業環境を出た後に付け足します。トークンは作業環境に渡しません |
| claude.aiのコネクターとアーティファクト | claude.aiのアカウントでログインしていれば使えます |

履歴、ログイン情報、`.env` や秘密鍵のようなファイルは写しません。

最初から使えるコマンドは、`git`、`gh`、`curl`、`jq`、`go`、`node`、`npm`、`pnpm`、`python3`、`pip` です。ほかは `apt-get` などで入れられます。作業環境のCPUはソフトウェアで再現しているため、大きなプログラムのビルドには時間がかかります。

### リポジトリ

宛先でClaudeを選ぶと、入力欄でリポジトリを選べます。最初に任せた後は変えられません。

- **このパソコンにあるもの**: 普段のClaude Codeで使ったことのあるリポジトリが並びます。ダウンロードはしません
- **GitHubにあるもの**: `owner/name` かURLで指定します。一度取得したものを手元に残し、次からは差分だけを取得します

初めて使うときに、リポジトリごとに1つだけ独立した複製を作ります。次の会話からはそれを使い、手元で増えたコミットだけを渡します。元のリポジトリが作業中に変わることはありません。

- コミットとブランチは、どの会話からも見えます。手元のブランチは `local/<ブランチ名>` として見えます
- 作業フォルダーは会話ごとに分けます（`git worktree`）。コミットしていない変更は、ほかの会話から見えず、アプリを終了しても残ります
- 手元のコミットしていない変更や、`.env` のように管理していないファイルは渡しません。`node_modules` なども、必要なら作業環境の中で入れ直します
- 30日使っていない作業フォルダーは消します。コミットしていない変更があるものは残します

作業の結果は、「手元に取り込む」を押すと `claude/<ブランチ名>` として元のリポジトリに入ります。今のブランチや作業中のファイルは変わりません。Claudeに、GitHubへのpushやPRの作成まで頼むこともできます。

ディスクが残らない環境では、`-repo-store` に、オブジェクトストレージをマウントしたフォルダーなどを指定してください。リポジトリを1つのファイルとして保存し、次の起動で使います。

### 安全のしくみ

Claude Codeは、[goccy/go-linux](https://github.com/goccy/go-linux)がアプリの中で動かすLinuxで実行します。

- 見えるのは、会話ごとの作業フォルダー、選んだリポジトリの複製、Claude Codeの設定とログイン情報の写し、パッケージのキャッシュだけです。Vaultやほかのファイルは見えません
- このパソコンやLANの中には、どの設定でも接続できません
- Claudeの推論とログインに必要な接続（`*.anthropic.com`、`claude.ai`、`claude.com` とそのサブドメイン）は、尋ねずに許可します
- **MCPサーバーはこのパソコンで動きます。** ファイルを操作できるMCPサーバーを設定していると、そのツールを通じて隔離の外のファイルにも手が届きます
- Claudeのログイン情報は作業するLinuxの中から読めます。AutoとBypass Permissionsでは接続先を制限しないため、信頼できないファイルを扱うときは「確認する」を選んでください

### 作業環境の寿命

作業環境は会話ごとに用意し、15分使わなければ止めます。それまでは、入れたソフトや裏で動かしたプログラムも残り、次の発言にすぐ答えられます。宛先でClaudeを選んだ時点で起動を始めるので、最初の発言もあまり待ちません。作業していない環境を残しておくのは新しいものから2つまでで、1つにつき1GBほどのメモリを使います。

止まった後に続きを頼むと、会話と作ったファイルを引き継いで起動し直します。入れたソフトは引き継ぎません。

### 作ったファイルと記録

作ったファイルのうち、選んだものだけをVaultの `Claude/<会話の題名>/` に保存します。保存しないファイルは、アプリを終了すると消えます。

いつ、何を、どのモデルに任せ、どこへ接続したかは、Vaultの `.go-llama-chat/delegations.jsonl` に残します。サイドバー下部の「委任の記録」から見られます。

| 置き場所（macOSの場合） | 中身 |
| --- | --- |
| `~/Library/Application Support/go-llama-chat/claude/` | Claude Codeのログイン情報と履歴 |
| `~/Library/Application Support/go-llama-chat/repositories/` | リポジトリの複製と、会話ごとの作業フォルダー |
| `~/Library/Caches/go-llama-chat/` | ダウンロードしたClaude Code・Linux・道具、GitHubのリポジトリ、パッケージのキャッシュ |
| Vaultの `.go-llama-chat/claude.json` | 委任の設定 |

### コンテナイメージに含める

ビルド時に `claude` を入れて `-prepare-claude` を実行しておくと、起動した後のダウンロードが要りません。実行するときと同じユーザーで行ってください。

```dockerfile
RUN npm install -g @anthropic-ai/claude-code
RUN server -prepare-claude
```

使えるのは、arm64のglibc版の `claude` だけです。Alpineやx86のイメージに入れたものはVMの中で動かないため、代わりに専用のものを `-prepare-claude` が取得します。

今のログインは、ブラウザがサーバーと同じマシンで動いていることを前提にしています。離れたサーバーやコンテナではログインできません。

### バイナリの配布

go-linuxはLinuxカーネルを含むため、ビルドしたバイナリを他人に配布するときはGPL-2.0の条件に従う必要があります。手元で動かすだけなら影響しません。詳しくは[go-linuxのLicense](https://github.com/goccy/go-linux#license)を見てください。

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
go run ./cmd/server -vault ~/path/to/vault -model ~/path/to/model.gguf  # APIサーバー
cd web && pnpm dev                                                      # http://localhost:5173 （/api は8080番へ中継）
```

画面だけを開発するときは、Goのサーバーもモデルもなしで動かせます。サンプルの会話が入っており、変更は再読み込みで元に戻ります。

```sh
cd web && pnpm dev:mock
```

```sh
go test -race ./... && golangci-lint run ./...
cd web && pnpm test && pnpm typecheck && pnpm lint && pnpm format:check
```

画面の見た目は `web/src/components/ui` に定義します。`web/src/screens` などの画面コンポーネントには `className` を書きません（oxlintで検査しています）。

`internal/claude` のテストは、Claude Codeの代わりにシェルスクリプトを、go-linuxに含まれる最小のLinuxで動かします。ダウンロードもログインも不要です。

`internal/llm` のテストは、決まった文字列だけを生成する極小のGGUFモデルをその場で作り、実際の推論エンジンで動かします。モデルの用意は不要です。

Webのテストと `pnpm dev:mock` では、APIを[MSW](https://mswjs.io/)で再現します（`web/src/mocks`）。APIを変えたら、こちらも合わせてください。ハンドラーのないリクエストがあると、テストは失敗します。
