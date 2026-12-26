#!/bin/bash
# vm.sh で作ったVMが、起動したときに実行する。結果はシリアルコンソールに書き、ログインせずに読む。
set -u
metadata() { curl -sf -H 'Metadata-Flavor: Google' "http://metadata.google.internal/computeMetadata/v1/instance/$1"; }
say() { echo "$*" | tee /dev/console; }
main() {
  local image runner modes host mode
  image=$(metadata attributes/bench-image)
  runner=$(metadata attributes/bench-runner)
  modes=$(metadata attributes/bench-modes)
  host=${image%%/*}
  apt-get update -q && apt-get install -y -q docker.io > /dev/null || return 1
  metadata service-accounts/default/token | sed 's/.*"access_token":"\([^"]*\)".*/\1/' |
    docker login -u oauth2accesstoken --password-stdin "https://$host" || return 1
  docker pull -q --platform linux/amd64 "$image" && docker create --name files --platform linux/amd64 "$image" boot || return 1
  mkdir -p /bench && docker cp files:/opt/cache /bench/cache && docker cp files:/opt/models /bench/models && docker cp files:/opt/guest-cache /bench/guest-cache || return 1
  docker rm files > /dev/null
  docker pull -q "$runner" || return 1
  say "BENCH-VM prepared"
  for mode in $modes; do
    sync && echo 3 > /proc/sys/vm/drop_caches # 毎回、ディスクから読ませる
    docker run --rm -v /bench/cache:/opt/cache -v /bench/models:/opt/models -v /bench/guest-cache:/opt/guest-cache "$runner" "$mode" 2>&1 | tee /dev/console
  done
}
if main; then say "BENCH-VM finished"; else say "BENCH-VM failed"; fi
