# Claudeだけで答えるサーバー。手元のモデルは含めない。
#
# go-linuxがGPL-2.0のLinuxカーネルを含み、配布に条件があるため、非公開のレジストリにだけ置くこと。

FROM --platform=$BUILDPLATFORM node:24-trixie-slim AS web
WORKDIR /src
RUN corepack enable
COPY web/package.json web/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY web .
RUN pnpm build

FROM --platform=$BUILDPLATFORM golang:1.27-trixie AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
COPY web/embed.go web/
COPY --from=web /src/dist web/dist
ARG TARGETOS TARGETARCH
# GOAMD64は、モデルを指定して動かすときのため。v2以上でないと、go-llamaがSIMDを使わない。
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOAMD64=v2 go build -trimpath -o /out/server ./cmd/server

FROM debian:trixie-slim AS base
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates git \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --create-home --uid 1000 app \
    && install -d -o app -g app /opt/cache/go-llama-chat
ENV HOME=/home/app XDG_CACHE_HOME=/opt/cache
USER app

# 作業環境（Linux、道具、Claude Code）を、起動した後にダウンロードしないように入れておく。
#
# 取得したものはビルドをまたいで使い回し、アプリを変えても、Claude Codeの新しい版だけを取り直す。
# Linuxも取り直すなら: docker builder prune --filter type=exec.cachemount
FROM base AS claude
COPY --from=build /out/server /usr/local/bin/server
RUN --mount=type=cache,target=/download,uid=1000,gid=1000 \
    XDG_CACHE_HOME=/download server -prepare-claude \
    && cd /download/go-llama-chat \
    && version=$(sed 's/.*"claudeVersion":"\([^"]*\)".*/\1/' environment.json) \
    && find claude-code claude-native -mindepth 1 -maxdepth 1 ! -name "$version" -exec rm -r {} + \
    && cp -R environment.json linux.img tools claude-code claude-native /opt/cache/go-llama-chat/

FROM base
# 中身が前と同じならレイヤーも同じになり、送り直さずに済む。大きく、変わりにくいものから並べる。
COPY --from=claude --chown=app:app /opt/cache/go-llama-chat/linux.img /opt/cache/go-llama-chat/
COPY --from=claude --chown=app:app /opt/cache/go-llama-chat/tools /opt/cache/go-llama-chat/tools
COPY --from=claude --chown=app:app /opt/cache/go-llama-chat/claude-code /opt/cache/go-llama-chat/claude-code
# 作業環境を起動せずに、ログインとログアウトをするためのもの
COPY --from=claude --chown=app:app /opt/cache/go-llama-chat/claude-native /opt/cache/go-llama-chat/claude-native
COPY --from=claude --chown=app:app /opt/cache/go-llama-chat/environment.json /opt/cache/go-llama-chat/
COPY --from=build /out/server /usr/local/bin/server
# コンテナの中のlocalhostには、ブラウザが戻ってこられない。ログインでは、コードを貼り付けてもらう。
ENV GO_LLAMA_CHAT_ADDR=0.0.0.0:8080 GO_LLAMA_CHAT_VAULT=/home/app/vault GO_LLAMA_CHAT_REMOTE_LOGIN=true
EXPOSE 8080
ENTRYPOINT ["server"]
