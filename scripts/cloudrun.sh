#!/bin/bash
# Cloud Runで、自分だけが開けるサービスとして動かす。
#
#   export PROJECT_ID=<GCPプロジェクト>
#   ./scripts/cloudrun.sh setup    レジストリ、サービスアカウント、保存先を作る（最初に1回だけ）
#   gh auth token | ./scripts/cloudrun.sh token
#                                  GitHubのトークンをSecret Managerに保存する（任意）
#   ./scripts/cloudrun.sh settings 普段のClaude Codeの設定を送る（任意。変えたらもう一度）
#   ./scripts/cloudrun.sh build    イメージを手元で作る（GCPには触らない）
#   ./scripts/cloudrun.sh deploy   イメージを作って送り、サービスとジョブを更新する
#   ./scripts/cloudrun.sh open     このパソコンの http://127.0.0.1:8080 で開けるようにする
#   ./scripts/cloudrun.sh clean    作ったものを、会話とClaudeのログイン情報も含めてすべて消す
#
# 東京以外で動かすなら、REGION も指定する。APIの有効化など、プロジェクト全体の設定は変えない。
set -euo pipefail
cd "$(dirname "$0")/.."

REGION=${REGION:-asia-northeast1}
NAME=go-llama-chat
JOB=$NAME-worker
SECRET=$NAME-github-token
LOCAL_IMAGE=$NAME:local

say() { printf '\n== %s\n' "$*" >&2; }
die() { echo "$*" >&2; exit 1; }
gc() { gcloud --project "$PROJECT_ID" --quiet "$@"; }
need_project() {
  [ -n "${PROJECT_ID:-}" ] || die "PROJECT_ID を指定してください"
  IMAGE=$REGION-docker.pkg.dev/$PROJECT_ID/$NAME/server:latest
  ACCOUNT=$NAME@$PROJECT_ID.iam.gserviceaccount.com
  BUCKET=gs://$PROJECT_ID-$NAME
}
need_apis() {
  local enabled api
  enabled=$(gc services list --enabled --format='value(config.name)')
  for api in "$@"; do
    grep -qx "$api.googleapis.com" <<< "$enabled" ||
      die "$api.googleapis.com が無効です。有効にするなら: gcloud services enable $api.googleapis.com --project $PROJECT_ID"
  done
}

# 作ったばかりのサービスアカウントは、使えるようになるまで少しかかることがある。
retry() {
  local i
  for i in 1 2 3; do
    "$@" && return
    echo "10秒後にやり直します（$i/3）" >&2
    sleep 10
  done
  return 1
}

build() {
  say "イメージを作る"
  docker build --platform linux/amd64 --provenance=false --sbom=false -t "$LOCAL_IMAGE" .
}

setup() {
  need_project
  need_apis run artifactregistry iam storage
  say "非公開のレジストリ、サービスアカウント、保存先"
  gc artifacts repositories describe "$NAME" --location "$REGION" > /dev/null 2>&1 ||
    gc artifacts repositories create "$NAME" --location "$REGION" --repository-format docker
  # プロジェクトの権限は何も付けない。使ってよいものだけを、token のように1つずつ許可する。
  gc iam service-accounts describe "$ACCOUNT" > /dev/null 2>&1 ||
    gc iam service-accounts create "$NAME" --display-name "$NAME"
  # 会話とClaudeのログイン情報を置くため、公開できないようにし、消したものや古いものも残さない。
  gc storage buckets describe "$BUCKET" > /dev/null 2>&1 ||
    gc storage buckets create "$BUCKET" --location "$REGION" --uniform-bucket-level-access \
      --public-access-prevention --soft-delete-duration=0
  retry gc storage buckets add-iam-policy-binding "$BUCKET" --member "serviceAccount:$ACCOUNT" \
    --role roles/storage.objectUser > /dev/null
}

token() {
  need_project
  need_apis secretmanager
  [ ! -t 0 ] || die "トークンは標準入力で渡してください。例: gh auth token | $0 token"
  local value
  value=$(cat)
  [ -n "$value" ] || die "トークンが空です"
  say "GitHubのトークンを保存する"
  gc secrets describe "$SECRET" > /dev/null 2>&1 || gc secrets create "$SECRET" --replication-policy automatic
  printf %s "$value" | gc secrets versions add "$SECRET" --data-file=-
  retry gc secrets add-iam-policy-binding "$SECRET" --member "serviceAccount:$ACCOUNT" \
    --role roles/secretmanager.secretAccessor > /dev/null
  say "次の deploy から使います"
}

settings() {
  need_project
  need_bucket
  [ -f web/dist/index.html ] || die "先に画面をビルドしてください: (cd web && pnpm install && pnpm build)"
  local tmp
  tmp=$(mktemp -d)
  # shellcheck disable=SC2064 # 関数を抜けると tmp は見えなくなるため、ここで展開しておく
  trap "rm -r '$tmp'" EXIT
  say "普段のClaude Codeの設定をまとめる"
  go run ./cmd/server -save-claude-settings -claude-store "$tmp"
  say "送る"
  gc storage cp "$tmp/settings.tar.gz" "$BUCKET/claude/settings.tar.gz"
  say "次に作業環境を起動したときから使います"
}

need_bucket() {
  gc storage buckets describe "$BUCKET" > /dev/null 2>&1 || die "保存先がありません。もう一度実行してください: $0 setup"
}

deploy() {
  need_project
  need_bucket
  build
  say "イメージを送る（初回は1GBほど）"
  docker tag "$LOCAL_IMAGE" "$IMAGE"
  docker push "$IMAGE"

  local secrets=--clear-secrets url status
  if gc secrets describe "$SECRET" > /dev/null 2>&1; then secrets=--set-secrets=GH_TOKEN=$SECRET:latest; fi
  # 4GiBでは作業環境が起動しない。8 CPUにしても、ビルドは速くならない。
  # 失敗しても自動ではやり直さない。画面で「続きから再開」を押したときに、新しく起動する。
  say "Claudeが作業するジョブを更新する"
  retry gc run jobs deploy "$JOB" --region "$REGION" --image "$IMAGE" --args=-job-worker \
    --add-volume "name=store,type=cloud-storage,bucket=${BUCKET#gs://},mount-options=uid=1000;gid=1000" \
    --add-volume-mount volume=store,mount-path=/store \
    --update-env-vars "GO_LLAMA_CHAT_CLAUDE_STORE=/store/claude,GO_LLAMA_CHAT_REPO_STORE=/store/repos,GO_LLAMA_CHAT_BUCKET=$BUCKET/data,GO_LLAMA_CHAT_IDLE_TIMEOUT=${IDLE_TIMEOUT:-15m}" \
    --cpu 4 --memory 8Gi --tasks 1 --max-retries 0 --task-timeout 24h \
    --service-account "$ACCOUNT" "$secrets"
  # サービスに許可するのは、このジョブの起動と停止だけ。設定を変えての起動は許可しない。
  retry gc run jobs add-iam-policy-binding "$JOB" --region "$REGION" --member "serviceAccount:$ACCOUNT" \
    --role roles/run.jobsExecutor > /dev/null

  say "サービスを更新する（非公開）"
  # 作業を頼んでいる途中の停止の指示など、プロセスの中だけにある状態があるため、2台以上では動かさない。
  # HTTP/2でないと32MiBを超える添付を受け取れない。大きな添付や長い作業の途中で切れないよう、制限時間も延ばす。
  retry gc run deploy "$NAME" --region "$REGION" --image "$IMAGE" \
    --add-volume "name=store,type=cloud-storage,bucket=${BUCKET#gs://},mount-options=uid=1000;gid=1000" \
    --add-volume-mount volume=store,mount-path=/store \
    --update-env-vars "GO_LLAMA_CHAT_CLAUDE_STORE=/store/claude,GO_LLAMA_CHAT_BUCKET=$BUCKET/data,GO_LLAMA_CHAT_JOB=projects/$PROJECT_ID/locations/$REGION/jobs/$JOB" \
    --use-http2 --timeout 3600 \
    --cpu 1 --memory 1Gi --min 0 --max-instances 1 --execution-environment gen2 --cpu-boost \
    --service-account "$ACCOUNT" --no-allow-unauthenticated "$secrets"

  url=$(gc run services describe "$NAME" --region "$REGION" --format 'value(status.url)')
  status=$(curl -sS -o /dev/null -w '%{http_code}' "$url/api/model")
  [ "$status" = 403 ] || die "認証なしのアクセスを断りませんでした（${status}）。公開されていないかを確かめてください: $url"
  say "認証なしでは開けないことを確かめました。開くには: $0 open"
}

open() {
  need_project
  gc run services proxy "$NAME" --region "$REGION" --port "${PORT:-8080}"
}

clean() {
  need_project
  gc run services delete "$NAME" --region "$REGION" || true
  gc run jobs delete "$JOB" --region "$REGION" || true
  gc artifacts repositories delete "$NAME" --location "$REGION" || true
  gc secrets delete "$SECRET" || true
  gc storage rm --recursive "$BUCKET" || true
  gc iam service-accounts delete "$ACCOUNT" || true
}

case "${1:-}" in
setup | token | settings | build | deploy | open | clean) "$1" ;;
*) sed -n '2,16s/^# \{0,1\}//p' "scripts/$(basename "$0")"; exit 2 ;;
esac
