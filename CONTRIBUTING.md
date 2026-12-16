# 贡献指南

感谢愿意改进 DeadDrop！

## 本地环境

- Go >= 1.25
- 依赖使用纯 Go 的 `modernc.org/sqlite`，无需 CGO

## 开发与测试

```bash
make run          # go run . -addr 127.0.0.1:8787 -db /tmp/deaddrop.db
make test         # go test ./...
make vet          # go vet ./...
make build        # CGO_ENABLED=0 静态单文件
```

Docker Compose 快速启动：

```bash
make compose-up   # docker compose up -d --build
make smoke        # curl -fsS http://127.0.0.1:8787/healthz
make compose-down
```

自动化 agent 的启动、API 冒烟与约束见 [AGENTS.md](AGENTS.md)。

## 约定

- 服务端永远只把密文载荷当作不透明数据：**不要解析、记录或回显载荷内容**。
- 日志只打印空间 ID 前 8 位。
- 保持无状态/无用户体系的设计，不要往服务端引入业务鉴权或明文数据。
- 提交前请确保 `go test ./...` 通过。
- 提交即表示你同意以 MIT License 授权你的贡献。

安全漏洞请按 [SECURITY.md](SECURITY.md) 私下报告。
