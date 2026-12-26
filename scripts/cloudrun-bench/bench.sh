#!/bin/bash
# Cloud Runでの実測（#17）。Claudeへのログインはしない。
#
#   export PROJECT_ID=<GCPプロジェクト> MODEL=<GGUFファイル>
#   ./bench.sh build     イメージを手元で作る（GCPには触らない）
#   ./bench.sh setup     レジストリ、権限のないサービスアカウント、ジョブ、非公開のサービスを作る
#   ./bench.sh measure   計測し、結果を out/results に集める（part を指定すると、その分だけ）
#   ./bench.sh rerun 2 boot boot   指定したCPU数のジョブだけを、今の設定で測り直す
#   ./bench.sh cached    作り直したイメージで、キャッシュありの計測だけをする
#   ./bench.sh collect   ログだけを集め直す
#   ./bench.sh clean     setup で作ったものだけを消す
#
# 名前はすべて go-llama-bench で始まる。APIの有効化など、プロジェクト全体の設定は変えない。
set -euo pipefail
cd "$(dirname "$0")"

REGION=${REGION:-asia-northeast1}
NAME=go-llama-bench
OUT=$PWD/out
RESULTS=$OUT/results
LOCAL_IMAGE=$NAME:local
CPUS="2 4 8" # ジョブを、CPUの数ごとに作る

say() { printf '\n== %s\n' "$*" >&2; }
die() { echo "$*" >&2; exit 1; }
gc() { gcloud --project "$PROJECT_ID" --quiet "$@"; }
need_project() {
  [ -n "${PROJECT_ID:-}" ] || die "PROJECT_ID を指定してください"
  IMAGE=$REGION-docker.pkg.dev/$PROJECT_ID/$NAME/bench:latest
  ACCOUNT=$NAME@$PROJECT_ID.iam.gserviceaccount.com
}
# 作業環境のLinuxが起動時に4GiBを確保するため、4GiBのジョブでは起動に失敗する。
memory_for() { case $1 in 2 | 4) echo 8Gi ;; 8) echo 16Gi ;; esac }

# copy は、Macではファイルの実体を共有し、ディスクを使わない。
copy() { if [ "$(uname)" = Darwin ]; then cp -Rc "$@"; else cp -R "$@"; fi; }

build() {
  local root cache stage=$OUT/image
  root=$(git rev-parse --show-toplevel)
  cache=${CLAUDE_CACHE:-$HOME/Library/Caches/go-llama-chat}
  [ -f "${MODEL:-}" ] || die "MODEL にGGUFファイルを指定してください"
  [ -f "$cache/environment.json" ] || die "先に go run ./cmd/server -prepare-claude を実行してください"
  [ -f "$root/web/dist/index.html" ] || die "先に (cd web && pnpm install && pnpm build) を実行してください"

  say "ファイルを集める"
  rm -rf "$stage" && mkdir -p "$stage/bench" "$stage/cache"
  # 作業環境のLinuxはarm64を再現したものなので、Macで取得したものをx86でもそのまま使える。
  copy "$cache/environment.json" "$cache/linux.img" "$cache/tools" "$cache/claude-code" "$stage/cache/"
  copy "$MODEL" "$stage/model.gguf"
  [ -f "$OUT/guest-cache.tar" ] || prime "$cache"
  copy "$OUT/guest-cache.tar" "$stage/guest-cache.tar"
  cp Dockerfile "$stage/" && cp entrypoint.sh "$stage/bench/"
  git -C "$root" archive HEAD -o "$stage/bench/source.tar"
  (
    cd "$root"
    # v2以上でないと、go-llamaがSIMDを使わず、生成がとても遅くなる。
    export CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOAMD64=v2
    go build -o "$stage/bench/server" ./cmd/server
    go test -c -tags cloudbench -o "$stage/bench/claude.test" ./internal/claude
    go test -c -tags cloudbench -o "$stage/bench/llm.test" ./internal/llm
  )
  say "イメージを作る"
  docker build --platform linux/amd64 --provenance=false --sbom=false -t "$LOCAL_IMAGE" "$stage"
  rm -rf "$stage" # Go本体のソースを含み、残すとリポジトリの go test ./... に混ざる
}

# prime は、キャッシュありの計測で使うパッケージとビルドのキャッシュを、手元の作業環境で作る（10分ほど）。
prime() {
  local cache=$1 work=$OUT/prime root
  root=$(git rev-parse --show-toplevel)
  say "キャッシュを作る"
  mkdir -p "$work/cache"
  copy "$cache/environment.json" "$cache/linux.img" "$cache/tools" "$cache/claude-code" "$work/cache/"
  git -C "$root" archive HEAD -o "$work/source.tar"
  (cd "$root" && go test -c -tags cloudbench -o "$work/claude.test" ./internal/claude)
  CLOUDBENCH_CACHE=$work/cache CLOUDBENCH_SOURCE=$work/source.tar \
    "$work/claude.test" -test.run '^TestCloud(Go|Web)$' -test.timeout 30m
  COPYFILE_DISABLE=1 tar --no-xattrs -cf "$OUT/guest-cache.tar" -C "$work/cache/guest-cache" .
  chmod -R u+w "$work" && rm -rf "$work"
}

setup() {
  need_project
  docker image inspect "$LOCAL_IMAGE" > /dev/null 2>&1 || die "先に build を実行してください"
  local enabled api
  enabled=$(gc services list --enabled --format='value(config.name)')
  for api in run artifactregistry logging iam; do
    grep -qx "$api.googleapis.com" <<< "$enabled" ||
      die "$api.googleapis.com が無効です。有効にするなら: gcloud services enable $api.googleapis.com --project $PROJECT_ID"
  done
  say "レジストリとサービスアカウント"
  gc artifacts repositories describe "$NAME" --location "$REGION" > /dev/null 2>&1 ||
    gc artifacts repositories create "$NAME" --location "$REGION" --repository-format docker \
      --description "Cloud Runの計測用。終わったら消す"
  # 権限を何も付けないので、計測の中で動かすプログラムから、プロジェクトのほかのものには触れない。
  gc iam service-accounts describe "$ACCOUNT" > /dev/null 2>&1 ||
    gc iam service-accounts create "$NAME" --display-name "Cloud Runの計測用（権限なし）"
  say "イメージを送る（1GB以上あります）"
  docker tag "$LOCAL_IMAGE" "$IMAGE"
  docker push "$IMAGE"
  local cpu
  for cpu in $CPUS; do
    say "ジョブ $NAME-$cpu"
    retry gc run jobs deploy "$NAME-$cpu" --region "$REGION" --image "$IMAGE" --args boot \
      --cpu "$cpu" --memory "$(memory_for "$cpu")" --tasks 1 --max-retries 0 --task-timeout 1h \
      --service-account "$ACCOUNT"
  done
  say "サービス（非公開）"
  retry gc run deploy "$NAME" --region "$REGION" --image "$IMAGE" --args serve \
    --cpu 4 --memory 4Gi --min 0 --max-instances 1 --execution-environment gen2 --cpu-boost \
    --timeout 600 --service-account "$ACCOUNT" --no-allow-unauthenticated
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

# execute はジョブを1回動かし、終わるまで待つ。失敗も結果なので、止めずに続ける。
execute() {
  local job=$NAME-$1 mode=$2 id file done=""
  id=$(gc run jobs execute "$job" --region "$REGION" --args "$mode" --async --format 'value(metadata.name)' 2> /dev/null) || true
  [ -n "$id" ] || { echo "$job: $mode を始められませんでした" >&2; return 0; }
  # 起動を指示した時刻は、Cloud Runが実行を作った時刻（creationTimestamp）で測る。
  file=$RESULTS/$mode.$1cpu.$id.execution.json
  while [ -z "$done" ]; do
    sleep 5
    gc run jobs executions describe "$id" --region "$REGION" --format json > "$file.tmp" 2> /dev/null || continue
    done=$(jq -r '.status.conditions[]? | select(.type == "Completed" and .status != "Unknown") | "\(.status) \(.message // "")"' "$file.tmp")
  done
  mv "$file.tmp" "$file"
  echo "$job: $mode $done" >&2
}

# executions は、指定したものを順に実行する。例: executions 4 boot boot
executions() {
  local cpu=$1 mode
  shift
  for mode in "$@"; do execute "$cpu" "$mode"; done
}

epoch() { perl -MTime::HiRes=time -e 'printf "%.3f", time'; }

# service は、停止した状態からの応答と、発言への返答の時間を測る。
service() {
  local url token round id started
  url=$(gc run services describe "$NAME" --region "$REGION" --format 'value(status.url)')
  for round in 1 2 3; do
    say "サービス: $round/3"
    gc run services update "$NAME" --region "$REGION" --scaling 0
    sleep 30 # 動いているものが止まるのを待つ
    gc run services update "$NAME" --region "$REGION" --scaling auto
    sleep 15
    token=$(gcloud auth print-identity-token)
    started=$(epoch)
    curl -sS -o /dev/null -H "Authorization: Bearer $token" "$url/api/model" \
      -w "{\"round\":$round,\"started\":$started,\"status\":%{http_code},\"cold_seconds\":%{time_total}}\n" |
      tee -a "$RESULTS/service.jsonl"
    curl -sS -o /dev/null -H "Authorization: Bearer $token" "$url/api/model" \
      -w "{\"round\":$round,\"status\":%{http_code},\"warm_seconds\":%{time_total}}\n" | tee -a "$RESULTS/service.jsonl"
    id=$(curl -sS -X POST -H "Authorization: Bearer $token" "$url/api/sessions" | jq -r .id)
    # 行ごとに、発言を送ってからの秒数を付ける。
    jq -nc --arg id "$id" '{id: $id, target: "local", messages: [{role: "user", parts: [{type: "text", text: "Cloud Runの特徴を200字ほどで説明してください。"}]}]}' |
      curl -sS -N -H "Authorization: Bearer $token" -H 'Content-Type: application/json' --data-binary @- "$url/api/chat" |
      perl -MTime::HiRes=time -ne 'BEGIN { $| = 1; $s = time } printf "%.3f %s", time - $s, $_ if /\S/' \
        > "$RESULTS/service.chat.$round.txt"
    tail -n 1 "$RESULTS/service.chat.$round.txt"
  done
}

job_log() {
  gc logging read "resource.type=\"cloud_run_job\" AND labels.\"run.googleapis.com/execution_name\"=\"$1\"" \
    --freshness 1d --limit 5000 --order asc --format json > "$2.tmp"
  # 終わった直後はまだ読めないことがある。その場合は、次の collect で集め直す。
  if [ "$(jq length "$2.tmp")" -gt 0 ]; then mv "$2.tmp" "$2"; else rm "$2.tmp"; fi
  echo "$([ -e "$2" ] && jq length "$2" || echo 0) 行: $1" >&2
}

collect() {
  need_project
  say "ログを集める"
  local file id
  for file in "$RESULTS"/*.execution.json; do
    [ -e "$file" ] || continue
    [ -s "${file%.execution.json}.log.json" ] && continue # 集め終わったもの
    id=$(jq -r .metadata.name "$file")
    job_log "$id" "${file%.execution.json}.log.json" &
    [ "$(jobs -r | wc -l)" -lt 6 ] || wait
  done
  wait
  gc logging read "resource.type=\"cloud_run_revision\" AND resource.labels.service_name=\"$NAME\"" \
    --freshness 7d --limit 5000 --order asc --format json > "$RESULTS/service.log.json"
}

measure() {
  need_project
  mkdir -p "$RESULTS"
  local part=${1:-all}
  case $part in all | boot | speed | service) ;; *) die "part は boot、speed、service のどれかです" ;; esac
  # 別々のマシンで動くので、同時に実行しても互いに影響しない。CPUの割り当ての上限に当たらないよう、合わせて20以下にする。
  if [ "$part" = all ] || [ "$part" = boot ]; then
    say "ジョブの起動（5分ほど）"
    executions 2 boot boot boot boot &
    executions 4 boot boot boot boot &
    executions 8 boot boot boot boot &
    wait
  fi
  if [ "$part" = all ] || [ "$part" = speed ] || [ "$part" = service ]; then say "速さとサービス"; fi
  if [ "$part" = all ] || [ "$part" = speed ]; then
    executions 2 jit llm go web &
    executions 4 jit llm go web &
    executions 8 jit llm go web tests &
  fi
  if [ "$part" = all ] || [ "$part" = service ]; then service & fi
  wait
  sleep 30 # ログが読めるようになるのを待つ
  collect
  say "結果: $RESULTS"
}

# rerun は、1つのジョブだけを測り直す。ほかの計測の途中でも使える。
rerun() {
  need_project
  mkdir -p "$RESULTS"
  gc run jobs update "$NAME-$1" --region "$REGION" --memory "$(memory_for "$1")"
  executions "$@"
  sleep 30
  collect
}

# cached は、作り直したイメージを送り、キャッシュありの計測だけをする。ほかの計測の途中でも使える。
cached() {
  need_project
  mkdir -p "$RESULTS"
  say "イメージを送る（増えた分だけ）"
  docker tag "$LOCAL_IMAGE" "$IMAGE"
  docker push "$IMAGE"
  local cpu
  for cpu in 2 4; do
    gc run jobs update "$NAME-$cpu" --region "$REGION" --image "$IMAGE" --memory "$(memory_for "$cpu")"
    executions "$cpu" cached_go cached_web &
  done
  wait
  sleep 30
  collect
}

clean() {
  need_project
  local cpu
  for cpu in $CPUS; do gc run jobs delete "$NAME-$cpu" --region "$REGION" || true; done
  gc run services delete "$NAME" --region "$REGION" || true
  gc artifacts repositories delete "$NAME" --location "$REGION" || true
  gc iam service-accounts delete "$ACCOUNT" || true
  say "残っているもの（何も出なければ、すべて消えています）"
  gc run jobs list --region "$REGION" --format 'value(metadata.name)' | grep "^$NAME" || true
  gc run services list --region "$REGION" --format 'value(metadata.name)' | grep "^$NAME" || true
  gc artifacts repositories list --location "$REGION" --format 'value(name)' | grep "$NAME" || true
  gc iam service-accounts list --format 'value(email)' | grep "^$NAME@" || true
}

case "${1:-}" in
build | setup | cached | collect | clean) "$1" ;;
measure) measure "${2:-all}" ;;
rerun)
  [ $# -ge 3 ] || die "例: ./bench.sh rerun 2 boot boot"
  shift
  rerun "$@"
  ;;
*) sed -n '2,14s/^# \{0,1\}//p' "$(basename "$0")"; exit 2 ;;
esac
