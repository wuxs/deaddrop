# DeadDrop Agent 指南

给自动化 agent 与人类贡献者的最短可执行路径。

## 项目约束（修改代码时不可破坏）

- 本服务是**零知识密文中转**：`ciphertext` 是不透明原始字符串，必须原样存、原样取；不要解析、校验业务结构、记录或回显载荷内容。
- 日志只打印空间 ID 前 8 位，不得打印完整空间 ID 或载荷。
- 不引入注册/登录/用户表/业务鉴权；空间 ID 本身是通行证。
- 保持纯 Go + `modernc.org/sqlite`（`CGO_ENABLED=0`），保持单二进制部署。
- API 契约：`GET/PUT/DELETE /api/blob/{spaceId}`、`GET /healthz`；`PUT` 用 `If-Match: <version>` 乐观锁，冲突返回 `409` + `{code,message,version}`。
- 不要把 `*.db`、运行时数据、凭据或本机路径提交进仓库或镜像。

## 快速启动

### 方式一：Docker Compose（推荐，零配置）

```bash
docker compose up -d --build
curl --retry 20 --retry-connrefused --retry-delay 1 -fsS http://127.0.0.1:8787/healthz
# 期望输出：ok

docker compose ps          # 健康状态应为 healthy
docker compose down        # 停止但保留数据卷
# docker compose down -v   # 连同数据卷一起删除（会丢数据）
```

默认只绑定 `127.0.0.1:8787`，数据在命名卷 `deaddrop-data`。需要改端口或绑定地址：

```bash
DEADDROP_PORT=18787 docker compose up -d --build
DEADDROP_BIND=0.0.0.0 docker compose up -d --build   # 仅内网/反代；公网必须 HTTPS
```

### 方式二：Go 直接运行（需要 Go >= 1.25）

```bash
make run
# 等价于：go run . -addr 127.0.0.1:8787 -db /tmp/deaddrop.db
```

### 方式三：反向代理部署

参考 `docker-compose.reverse-proxy.yml`：不暴露 ports，只接入外部反代网络。

## 配置

| 配置 | 命令行 | 环境变量 | 默认 |
|---|---|---|---|
| 监听地址 | `-addr` | `DEADDROP_ADDR` | `:8787` |
| SQLite 路径 | `-db` | `DEADDROP_DB` | `deaddrop.db` |

命令行参数优先于环境变量。

## API 冒烟流程

`spaceId` 是客户端派生的不透明字符串（当前为 64 位十六进制，最长 128）。

```bash
BASE=http://127.0.0.1:8787
SPACE=agent-smoke

# 创建 / 写入（首次可省略 If-Match，等价于版本 0）
curl -fsS -X PUT \
  -H 'If-Match: 0' \
  --data-binary 'opaque-ciphertext-example' \
  "$BASE/api/blob/$SPACE"
# => {"version":1}

# 读取
curl -fsS "$BASE/api/blob/$SPACE"
# => {"version":1,"ciphertext":"opaque-ciphertext-example","updatedAt":...}

# 用错误版本写入会得到 409 + 当前版本，数据不变
curl -sS -o /tmp/deaddrop-conflict.json -w '%{http_code}\n' \
  -X PUT -H 'If-Match: 0' --data-binary 'new-data' \
  "$BASE/api/blob/$SPACE"
# => 409

# 删除（幂等）
curl -fsS -X DELETE "$BASE/api/blob/$SPACE"
# => {"ok":true}
```

错误响应统一为 JSON：`{"code":"...","message":"..."}`；冲突时多一个 `"version"` 字段。

## 常用命令

| 目标 | 命令 |
|---|---|
| 编译 | `make build` 或 `CGO_ENABLED=0 go build -trimpath -o deaddrop .` |
| 测试 | `make test` 或 `go test ./...` |
| 健康检查 | `make smoke`（默认请求 `127.0.0.1:8787`） |
| 启动容器 | `make compose-up` |
| 停止容器 | `make compose-down` |
| 校验 compose | `docker compose config` |

## 修改后检查清单

1. `go test ./...` 通过。
2. `go vet ./...` 无告警。
3. `docker compose config` 能解析；如有 Docker，`docker compose up -d --build` 后 `curl /healthz` 返回 `ok`。
4. 若改了 HTTP 契约，同步更新 `README.md` 与 `internal/api/api_test.go`。
5. 不提交数据库文件、密钥、`.env` 或本地绝对路径。

## 目录速览

- `main.go`：flag/环境变量解析、启动 HTTP 服务。
- `internal/api/`：路由、请求解析、错误格式、乐观锁处理。
- `internal/store/`：SQLite 持久化与版本冲突逻辑。
- `Dockerfile`：多阶段构建；运行阶段非 root（uid 10001）、带 healthcheck。
- `docker-compose.yml`：零配置快速启动。
- `docker-compose.reverse-proxy.yml`：反向代理部署模板。
