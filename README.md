# DeadDrop

零知识加密 Blob 中转服务 —— 一个只负责「收密文、存密文、还密文」的极简中转站。

> 命名取自「死信箱（dead drop）」：双方不需要见面，把东西放在约定位置，另一方自行取走。
> 服务端只知道位置（不透明的空间 ID），不知道里面是什么，也不知道是谁放的。

```
Go + SQLite（modernc.org/sqlite，纯 Go 无 CGO）
```

## 它是什么

一个通用的**密文中转服务**：

- 客户端在本地把自己的数据加密成不透明密文后上传
- 另一个持有相同派生素材的客户端从同一空间拉取并本地解密
- 服务端**不持有解密能力**，也不理解数据内容
- 没有注册、登录、用户表；空间 ID 由客户端根据「空间名称 + 密钥」共同派生
  （名称不会上传，服务端看不到名称）

服务端可见：一个不可反推的空间 ID、版本号、密文长度、时间戳。  
服务端**不可见**：明文内容、空间名称、客户端身份、数据形态。

协议很简单：

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/blob/{spaceId}` | 取密文与版本；不存在返回 404 |
| PUT | `/api/blob/{spaceId}` | 写入密文，`If-Match: <version>` 乐观锁；版本不符返回 409 + 当前版本 |
| DELETE | `/api/blob/{spaceId}` | 清空该空间（幂等） |
| GET | `/healthz` | 健康检查，返回 `ok` |

`ciphertext` 由客户端产出（字符串，例如 base64），服务端**原样存原样取**，
不做解析、不校验业务结构。

**为什么需要乐观锁**：加密后服务端看不到载荷内容，冲突合并不可能在服务端做；
服务端只如实返回 409，由客户端重新「拉取 → 解密 → 合并 → 上传」。

## 快速开始

### 方式一：Docker Compose（推荐，零配置）

```bash
docker compose up -d --build
curl --retry 20 --retry-connrefused --retry-delay 1 -fsS http://127.0.0.1:8787/healthz
# => ok

docker compose down        # 停止但保留数据卷
# docker compose down -v   # 连同数据卷一起删除（会丢数据）
```

默认行为：

- 本地构建镜像 `deaddrop:local`，不依赖镜像仓库或外部网络
- 只监听 `127.0.0.1:8787`，避免直接暴露到公网
- 数据放在命名卷 `deaddrop-data` 中，属主由镜像初始化，无需手动 `chown`
- 可用 `DEADDROP_PORT=18787` 改端口、`DEADDROP_BIND=0.0.0.0` 改监听地址
  （暴露到内网/公网时请自行加防火墙与 HTTPS）

### 方式二：Go 直接运行（需要 Go >= 1.25）

```bash
go run . -addr 127.0.0.1:8787 -db /tmp/deaddrop.db
# 或：make run
```

环境变量：`DEADDROP_ADDR`、`DEADDROP_DB`（命令行参数优先）。

### 方式三：反向代理部署

参考 [`docker-compose.reverse-proxy.yml`](docker-compose.reverse-proxy.yml)：
容器不暴露 `ports`，只接入外部反向代理网络；公网部署务必给反代配置 HTTPS。

### API 冒烟示例

```bash
BASE=http://127.0.0.1:8787
SPACE=demo-space

curl -fsS -X PUT -H 'If-Match: 0' --data-binary 'opaque-ciphertext-example' "$BASE/api/blob/$SPACE"
curl -fsS "$BASE/api/blob/$SPACE"
curl -fsS -X DELETE "$BASE/api/blob/$SPACE"
```

更完整的 curl 流程、命令表和自动化约束见 [`AGENTS.md`](AGENTS.md)。

## 测试

```bash
go test ./...    # 或 make test
go vet ./...     # 或 make vet
make build       # 静态单文件编译（CGO_ENABLED=0）
```

覆盖：乐观锁冲突（且冲突时不改数据）、空间隔离、404、删除幂等、
非法空间 ID、空/超大载荷、以及**密文逐字节往返一致**（防双重编码回归）。

## 安全说明

- **服务端被完全攻破时，攻击者拿到的也只是密文**；真正的风险在客户端密钥。
- 空间 ID 本身就是通行证：知道派生出的空间 ID 即可读写该空间，服务端不区分身份。
- 公网部署请务必使用 HTTPS，避免空间 ID 与密文被中间人截获。
- 默认限制单个密文载荷大小（32MB），避免单个请求写满磁盘。
- 日志只打印空间 ID 前 8 位，不回显载荷；修改代码时请保持这条。

更完整的漏洞报告方式见 [`SECURITY.md`](SECURITY.md)。

## 作为 Cookie Swapper Plus 的同步后端

[Cookie Swapper Plus](https://github.com/wuxs/cookieswapper-plus) 支持使用本服务作为可选的端到端加密云同步后端。
任何遵循相同 `GET/PUT/DELETE /api/blob/{spaceId}` 约定的客户端也可以接入；本服务不关心载荷格式。

## 许可

MIT License，见 [`LICENSE`](LICENSE)。
