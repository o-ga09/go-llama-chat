#!/bin/bash
# Cloud Runの代わりにVMを使う場合との比較（#17 の代替案）。bench.sh setup の後に使う。
#
#   export PROJECT_ID=<GCPプロジェクト>
#   ./vm.sh build     Armの実行ファイルのイメージを手元で作る（GCPには触らない）
#   ./vm.sh measure   VMを作って計測し、結果を out/results に集めて、VMを消す
#   ./vm.sh clean     途中で止めたときに、残ったVMを消す
#
# VMは、途中で止めても90分で自動的に消える。イメージなどは bench.sh clean で消す。
set -euo pipefail
cd "$(dirname "$0")"

REGION=${REGION:-asia-northeast1}
ZONE=${ZONE:-$REGION-b}
NAME=go-llama-bench
RESULTS=$PWD/out/results
# 名前の末尾、マシンの種類、OSのイメージ、ディスクの種類
MACHINES="arm4 c4a-standard-4 debian-12-arm64 hyperdisk-balanced
arm8 c4a-standard-8 debian-12-arm64 hyperdisk-balanced
x86 e2-standard-4 debian-12 pd-balanced"

say() { printf '\n== %s\n' "$*" >&2; }
die() { echo "$*" >&2; exit 1; }
gc() { gcloud --project "$PROJECT_ID" --quiet "$@"; }
need_project() {
  [ -n "${PROJECT_ID:-}" ] || die "PROJECT_ID を指定してください"
  REGISTRY=$REGION-docker.pkg.dev/$PROJECT_ID/$NAME
  ACCOUNT=$NAME@$PROJECT_ID.iam.gserviceaccount.com
}

build() {
  local root stage=$PWD/out/arm
  root=$(git rev-parse --show-toplevel)
  rm -rf "$stage" && mkdir -p "$stage"
  cp Dockerfile.arm "$stage/Dockerfile" && cp entrypoint.sh "$stage/"
  git -C "$root" archive HEAD -o "$stage/source.tar"
  (
    cd "$root"
    export CGO_ENABLED=0 GOOS=linux GOARCH=arm64
    go test -c -tags cloudbench -o "$stage/claude.test" ./internal/claude
    go test -c -tags cloudbench -o "$stage/llm.test" ./internal/llm
  )
  docker build --platform linux/arm64 --provenance=false --sbom=false -t "$NAME:arm" "$stage"
}

# run_vm は、VMを1台作り、終わるまで待って結果を保存し、消す。
run_vm() {
  local vm=$NAME-$1 type=$2 family=$3 disk=$4 runner=$REGISTRY/arm:latest file=$RESULTS/vm.$2.txt i
  [ "$family" = debian-12 ] && runner=$REGISTRY/bench:latest
  # 外からの接続は使わない。権限は、このレジストリを読むことだけ。
  gc compute instances create "$vm" --zone "$ZONE" --machine-type "$type" \
    --image-family "$family" --image-project debian-cloud --boot-disk-size 30GB --boot-disk-type "$disk" \
    --service-account "$ACCOUNT" --scopes cloud-platform \
    --max-run-duration 90m --instance-termination-action DELETE \
    --metadata "bench-image=$REGISTRY/bench:latest,bench-runner=$runner" \
    --metadata-from-file startup-script=vm-startup.sh > /dev/null || { echo "$vm を作れませんでした" >&2; return 0; }
  for i in $(seq 1 500); do
    sleep 10
    gc compute instances get-serial-port-output "$vm" --zone "$ZONE" > "$file.tmp" 2> /dev/null || continue
    mv "$file.tmp" "$file"
    grep -qE 'BENCH-VM (finished|failed)' "$file" && break
  done
  echo "$vm: $(grep -oE 'BENCH-VM (finished|failed)' "$file" | tail -n 1)（$((i * 10))秒ほど）" >&2
  gc compute instances delete "$vm" --zone "$ZONE" > /dev/null
}

measure() {
  need_project
  docker image inspect "$NAME:arm" > /dev/null 2>&1 || die "先に build を実行してください"
  gc services list --enabled --format='value(config.name)' | grep -qx compute.googleapis.com ||
    die "compute.googleapis.com が無効です。有効にするなら: gcloud services enable compute.googleapis.com --project $PROJECT_ID"
  mkdir -p "$RESULTS"
  say "イメージを送る"
  docker tag "$NAME:arm" "$REGISTRY/arm:latest" && docker push "$REGISTRY/arm:latest"
  gc artifacts repositories add-iam-policy-binding "$NAME" --location "$REGION" \
    --member "serviceAccount:$ACCOUNT" --role roles/artifactregistry.reader > /dev/null
  sleep 30 # 権限が行き渡るのを待つ
  say "VMで計測する"
  local suffix type family disk
  while read -r suffix type family disk; do
    run_vm "$suffix" "$type" "$family" "$disk" < /dev/null &
  done <<< "$MACHINES"
  wait
  clean
  say "結果: $RESULTS"
}

clean() {
  need_project
  local vms
  vms=$(gc compute instances list --filter "zone:$ZONE AND name~^$NAME-(arm4|arm8|x86)\$" --format 'value(name)')
  [ -z "$vms" ] && { say "VMは残っていません"; return; }
  # shellcheck disable=SC2086 # 名前ごとに分ける
  gc compute instances delete $vms --zone "$ZONE"
}

case "${1:-}" in
build | measure | clean) "$1" ;;
*) sed -n '2,9s/^# \{0,1\}//p' "$(basename "$0")"; exit 2 ;;
esac
