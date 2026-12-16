# 多阶段构建：产出只含静态二进制的极小镜像。
#
# 能这么干净是因为 modernc.org/sqlite 是**纯 Go 实现**（不依赖 CGO）——
# 不需要 gcc、不需要目标平台的 glibc，CGO_ENABLED=0 直接出静态二进制，
# 运行阶段用 alpine 就够（甚至能上 scratch，留 alpine 是为了有 shell 便于排查）。

# ── 构建阶段 ──
# 版本必须 >= go.mod 里声明的 go 指令（现在是 1.25.0），否则会报
# "go.mod requires go >= 1.25.0 (running go 1.24.x; GOTOOLCHAIN=local)"。
# 注意默认的 GOTOOLCHAIN=local 不允许容器里自动下载工具链，所以这里
# 必须写对版本，不能指望它自己升级。
FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS build

WORKDIR /src

# 先只拷依赖描述文件并下载：这样改业务代码时这层缓存不会失效，
# 重建时不必重新拉整个依赖树。
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# CGO_ENABLED=0 是刻意的：纯 Go 的 sqlite 驱动不需要 CGO，
# 关掉才能出静态二进制、才能用 alpine 运行。
# -trimpath 去掉构建机的绝对路径（不泄露构建环境，也让构建可复现）。
# -ldflags="-s -w" 去掉符号表与调试信息，镜像更小。
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/deaddrop .

# ── 运行阶段 ──
FROM alpine:3.20

# ca-certificates：将来若服务端要发起出站 HTTPS 请求会需要
RUN apk add --no-cache ca-certificates tzdata \
    && adduser -D -H -u 10001 app

# 数据目录归非 root 用户所有 —— SQLite 要在里面建库建 WAL。
# 挂载卷时注意：宿主目录的属主需要对应（见 docker-compose.yml 的说明）。
RUN mkdir -p /data && chown -R app:app /data

COPY --from=build /out/deaddrop /usr/local/bin/deaddrop

# 非 root 运行。即便容器被攻破，攻击者拿到的权限也有限。
USER app
WORKDIR /data

# 只存密文，默认监听所有网卡（由 compose 的网络隔离控制可达性）
ENV DEADDROP_ADDR=":8787" \
    DEADDROP_DB="/data/deaddrop.db"

EXPOSE 8787

# 用 busybox 自带的 wget 做健康检查，不额外装东西
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8787/healthz || exit 1

ENTRYPOINT ["/usr/local/bin/deaddrop"]
