# 贡献指南

感谢愿意改进 DeadDrop！

## 本地环境

- Go >= 1.25
- 依赖使用纯 Go 的 `modernc.org/sqlite`，无需 CGO

## 开发与测试

```bash
go run . -addr :8787 -db deaddrop.db
go test ./...
```

## 约定

- 服务端永远只把密文载荷当作不透明数据：**不要解析、记录或回显载荷内容**。
- 日志只打印空间 ID 前 8 位。
- 保持无状态/无用户体系的设计，不要往服务端引入业务鉴权或明文数据。
- 提交前请确保 `go test ./...` 通过。
- 提交即表示你同意以 MIT License 授权你的贡献。

安全漏洞请按 [SECURITY.md](SECURITY.md) 私下报告。
