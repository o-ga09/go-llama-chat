# Cloud Runでの実測（#17）に使うイメージ。bench.sh build が、必要なファイルを集めてからビルドする。
# go-linuxがGPL-2.0のLinuxカーネルを含むため、非公開のレジストリにだけ置くこと。
FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates git && rm -rf /var/lib/apt/lists/*
ENV HOME=/root XDG_CACHE_HOME=/opt/cache \
    CLOUDBENCH_SOURCE=/opt/bench/source.tar CLOUDBENCH_MODEL=/opt/models/model.gguf \
    CLOUDBENCH_GUEST_CACHE=/opt/guest-cache/guest-cache.tar
COPY cache /opt/cache/go-llama-chat
COPY model.gguf /opt/models/model.gguf
COPY guest-cache.tar /opt/guest-cache/guest-cache.tar
COPY bench /opt/bench
ENTRYPOINT ["/opt/bench/entrypoint.sh"]
