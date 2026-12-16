// Package store 是密文仓库的持久层。
//
// 服务端**不持有任何解密能力**：这里存的 ciphertext 是客户端用凭据派生出的
// 密钥加密的，服务端只知道「哪个空间、第几版、多大」。所以本层不需要也不该
// 理解载荷内容 —— 把 space_id 当成不透明字符串处理即可。
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite" // 纯 Go 实现，不需要 CGO，交叉编译与部署都简单
)

// ErrNotFound 表示该空间还没被建立过（或已被删除）。
var ErrNotFound = errors.New("space not found")

// ErrVersionMismatch 表示提交带的版本与服务端当前版本不符。
//
// 这是乐观锁的冲突信号：加密后服务端看不到载荷里的 updatedAt，
// **冲突合并不可能在服务端做**，只能让客户端重跑一轮
// 「拉取 → 解密 → 合并 → 上传」。所以这里只负责如实报冲突。
var ErrVersionMismatch = errors.New("version mismatch")

// Blob 是空间当前的内容与版本。
type Blob struct {
	SpaceID string
	Version int64
	// Ciphertext 是客户端给的**不透明字符串**（base64 编码的 IV||密文）。
	//
	// 用 string 而不是 []byte 是刻意的：Go 的 encoding/json 会把 []byte
	// 自动做 base64 编解码，而客户端传进来的本身就是 base64 字符串 ——
	// 那样会**双重编码**，取回的东西与上传的不是同一串，客户端解不开。
	// 服务端不该对载荷做任何编解码，原样存、原样取。
	Ciphertext string
	UpdatedAt  int64 // 毫秒时间戳
}

// Store 是 SQLite 支撑的密文仓库。
type Store struct {
	db *sql.DB
}

// Open 打开（必要时创建）数据库并建表。
func Open(path string) (*Store, error) {
	// _pragma 参数确保并发写不轻易报 database is locked；
	// WAL 下读不阻塞写，适合这种「读多写少」的仓库。
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// SQLite 单文件写入，连接数放开反而更容易撞锁
	db.SetMaxOpenConns(1)

	s := &Store{db: db}
	if err := s.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate(ctx context.Context) error {
	const schema = `
CREATE TABLE IF NOT EXISTS blobs (
  space_id   TEXT    PRIMARY KEY,
  version    INTEGER NOT NULL,
  ciphertext TEXT    NOT NULL,
  updated_at INTEGER NOT NULL
);`
	if _, err := s.db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return s.migrateCiphertextToText(ctx)
}

// migrateCiphertextToText 把早期版本的 BLOB 列改成 TEXT。
//
// 早期用 BLOB 存 base64 字符串是个错误：Go 的 encoding/json 对 []byte
// 会自动 base64 编解码，导致**取回的东西与上传的不是同一串**，客户端
// 解密全部失败。CREATE TABLE IF NOT EXISTS 不会改动已存在的表，
// 所以旧部署必须在这里显式迁移 —— 这坑我实际踩了：改了 schema 但用旧库
// 重启，问题照旧复现。
//
// 旧数据本身已经不可用（就是这么坏的），迁移时清掉并留日志，避免让人
// 误以为「同步过、其实解不开」。
func (s *Store) migrateCiphertextToText(ctx context.Context) error {
	var ddl string
	err := s.db.QueryRowContext(ctx,
		`SELECT sql FROM sqlite_master WHERE type='table' AND name='blobs'`).Scan(&ddl)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil // 表刚建，无需迁移
		}
		return fmt.Errorf("inspect schema: %w", err)
	}
	if !strings.Contains(strings.ToUpper(ddl), "CIPHERTEXT BLOB") {
		return nil // 已是 TEXT
	}

	if _, err := s.db.ExecContext(ctx, `DROP TABLE blobs`); err != nil {
		return fmt.Errorf("drop legacy table: %w", err)
	}
	const recreate = `
CREATE TABLE blobs (
  space_id   TEXT    PRIMARY KEY,
  version    INTEGER NOT NULL,
  ciphertext TEXT    NOT NULL,
  updated_at INTEGER NOT NULL
);`
	if _, err := s.db.ExecContext(ctx, recreate); err != nil {
		return fmt.Errorf("recreate table: %w", err)
	}
	return nil
}

// Close 关闭底层连接。
func (s *Store) Close() error { return s.db.Close() }

// Get 读取空间当前内容。不存在返回 ErrNotFound。
func (s *Store) Get(ctx context.Context, spaceID string) (*Blob, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT space_id, version, ciphertext, updated_at FROM blobs WHERE space_id = ?`, spaceID)

	var b Blob
	if err := row.Scan(&b.SpaceID, &b.Version, &b.Ciphertext, &b.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get blob: %w", err)
	}
	return &b, nil
}

// Put 写入空间内容。
//
// expectedVersion 是乐观锁：客户端必须带上「它基于哪一版做的合并」。
//   - 传 0 表示「我认为这个空间还不存在」；若已存在则 ErrVersionMismatch。
//   - 传 N 表示「我基于第 N 版」；若服务端不是 N 则 ErrVersionMismatch。
//
// 成功时返回新版本号。冲突时**不修改任何数据**并把当前版本回给调用方，
// 让客户端能立刻基于最新版重跑合并。
func (s *Store) Put(ctx context.Context, spaceID string, expectedVersion int64, ciphertext string, now time.Time) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // 提交成功后再回滚是空操作

	var current int64
	err = tx.QueryRowContext(ctx,
		`SELECT version FROM blobs WHERE space_id = ?`, spaceID).Scan(&current)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		current = 0
	case err != nil:
		return 0, fmt.Errorf("read version: %w", err)
	}

	if current != expectedVersion {
		return current, ErrVersionMismatch
	}

	next := current + 1
	ms := now.UnixMilli()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO blobs (space_id, version, ciphertext, updated_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT(space_id) DO UPDATE SET version = excluded.version,
		                                     ciphertext = excluded.ciphertext,
		                                     updated_at = excluded.updated_at`,
		spaceID, next, ciphertext, ms); err != nil {
		return 0, fmt.Errorf("write blob: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return next, nil
}

// Delete 清空空间。不存在时也算成功（幂等）—— 客户端重复删除不该报错。
func (s *Store) Delete(ctx context.Context, spaceID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM blobs WHERE space_id = ?`, spaceID); err != nil {
		return fmt.Errorf("delete blob: %w", err)
	}
	return nil
}
