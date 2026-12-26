#!/bin/sh
# コンテナで動かすものを、1つ目の引数で選ぶ。
set -eu
cd /opt/bench
case "${1:-}" in
boot) exec ./claude.test -test.run '^TestCloudBoot$' -test.timeout 10m ;;
jit) exec ./claude.test -test.run '^TestCloudJIT$' -test.timeout 20m ;;
go) exec ./claude.test -test.run '^TestCloudGo$' -test.timeout 55m ;;
web) exec ./claude.test -test.run '^TestCloudWeb$' -test.timeout 55m ;;
cached_go) exec ./claude.test -test.run '^TestCloudCachedGo$' -test.timeout 55m ;;
cached_web) exec ./claude.test -test.run '^TestCloudCachedWeb$' -test.timeout 55m ;;
llm) exec ./llm.test -test.run '^TestCloudGenerate$' -test.timeout 30m ;;
tests)
  # 普段のテストを、Cloud Runの上でそのまま動かす。
  status=0
  ./llm.test -test.skip '^TestCloud' -test.v -test.timeout 10m || status=1
  ./claude.test -test.skip '^TestCloud' -test.v -test.timeout 30m || status=1
  exit "$status"
  ;;
serve) exec ./server -addr "0.0.0.0:${PORT:-8080}" -vault /tmp/vault -model "$CLOUDBENCH_MODEL" ;;
*)
  echo "usage: boot | jit | go | web | cached_go | cached_web | llm | tests | serve" >&2
  exit 2
  ;;
esac
