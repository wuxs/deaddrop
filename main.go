// deaddrop —— 零知识加密 Blob 中转服务。
//
// **它不持有解密能力**：收到的是客户端用凭据派生密钥加密后的密文，
// 服务端只知道「哪个空间、第几版、多大」。所以这个进程即使被完全攻破，
// 攻击者拿到的也只是密文；真正的风险在客户端凭据（那才是密钥）。
//
// 因此本服务刻意没有注册/登录/用户表 —— 空间 ID 由客户端用凭据哈希得出，
// 知道凭据就能算出同一个 ID，不知道就算不出来。
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/wuxs/deaddrop/internal/api"
	"github.com/wuxs/deaddrop/internal/store"
)

func main() {
	var (
		addr    = flag.String("addr", envOr("DEADDROP_ADDR", ":8787"), "监听地址")
		dbPath  = flag.String("db", envOr("DEADDROP_DB", "deaddrop.db"), "SQLite 文件路径")
		verbose = flag.Bool("v", false, "输出调试日志")
	)
	flag.Parse()

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)

	st, err := store.Open(*dbPath)
	if err != nil {
		log.Error("打开数据库失败", "path", *dbPath, "err", err)
		os.Exit(1)
	}
	defer st.Close()

	srv := &http.Server{
		Addr:              *addr,
		Handler:           api.New(st, log).Routes(),
		ReadHeaderTimeout: 10 * time.Second,
		// 载荷可能到几十 MB，写超时给宽一点
		WriteTimeout: 60 * time.Second,
		ReadTimeout:  60 * time.Second,
	}

	// 启动横幅写清安全模型，避免运维误以为这里有明文数据
	log.Info("启动", "addr", *addr, "db", *dbPath)
	log.Info("本服务只存密文，无法解密；数据安全取决于客户端凭据是否泄露")

	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("监听失败", "err", err)
			os.Exit(1)
		}
	}()

	// 优雅退出：等正在处理的请求写完再关
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop

	log.Info("正在关闭…")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Error("关闭超时", "err", err)
		os.Exit(1)
	}
	log.Info("已退出")
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
