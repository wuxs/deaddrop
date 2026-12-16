// Package api 暴露密文仓库的 HTTP 接口。
//
// 设计要点：这里**没有注册、没有登录、没有用户表**。空间 ID 由客户端用凭据
// 哈希得出，服务端只把它当不透明字符串 —— 知道凭据就能算出同一个 ID，
// 不知道就算不出来。所以「空间 ID 本身就是通行证」，服务端不需要鉴权逻辑。
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/wuxs/deaddrop/internal/store"
)

const (
	// maxCiphertextBytes 限制单个空间的密文大小。
	// 实测一个 50 账号的库加密后约 1-2MB，留足余量到 32MB；
	// 没有上限的话一个请求就能把磁盘写满。
	maxCiphertextBytes = 32 << 20

	// maxSpaceIDLen 限制空间 ID 长度。它是 64 位十六进制（SHA-256），
	// 放宽到 128 是给以后换哈希算法留余量，也防止有人拿超长字符串塞满主键索引。
	maxSpaceIDLen = 128
)

// Server 持有依赖并实现 http.Handler。
type Server struct {
	store *store.Store
	log   *slog.Logger
	now   func() time.Time // 测试可注入固定时间
}

// New 构造 Server。
func New(st *store.Store, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	return &Server{store: st, log: log, now: time.Now}
}

// Routes 返回带路由的 handler。
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/blob/", s.handleBlob)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	return mux
}

// writeJSON 统一的响应写法。
func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

// errorBody 是错误响应体。**刻意不回显收到的载荷或密文**，
// 只给一个机器可读的 code 与一句人话，避免凭据意外进日志/响应。
type errorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Version int64  `json:"version,omitempty"` // 冲突时回当前版本，便于客户端重跑
}

func (s *Server) fail(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, errorBody{Code: code, Message: msg})
}

// spaceIDFromPath 从 /api/blob/{spaceId} 里取出并校验空间 ID。
func spaceIDFromPath(path string) (string, bool) {
	id := strings.TrimPrefix(path, "/api/blob/")
	// 不接受空、超长、或含路径分隔符的 ID（后者会让人拼出怪路径）
	if id == "" || len(id) > maxSpaceIDLen || strings.ContainsAny(id, "/?#") {
		return "", false
	}
	return id, true
}

func (s *Server) handleBlob(w http.ResponseWriter, r *http.Request) {
	spaceID, ok := spaceIDFromPath(r.URL.Path)
	if !ok {
		s.fail(w, http.StatusBadRequest, "bad_space_id", "空间 ID 无效")
		return
	}

	switch r.Method {
	case http.MethodGet:
		s.handleGet(w, r, spaceID)
	case http.MethodPut:
		s.handlePut(w, r, spaceID)
	case http.MethodDelete:
		s.handleDelete(w, r, spaceID)
	default:
		w.Header().Set("Allow", "GET, PUT, DELETE")
		s.fail(w, http.StatusMethodNotAllowed, "method_not_allowed", "只支持 GET / PUT / DELETE")
	}
}

func (s *Server) handleGet(w http.ResponseWriter, r *http.Request, spaceID string) {
	blob, err := s.store.Get(r.Context(), spaceID)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, http.StatusNotFound, "not_found", "该空间还没有数据")
		return
	}
	if err != nil {
		// 只记录空间 ID 前缀 —— 它是哈希，但也没必要整串进日志
		s.log.Error("读取空间失败", "space", shortID(spaceID), "err", err)
		s.fail(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"version":    blob.Version,
		"ciphertext": blob.Ciphertext, // 原样返回上传时的那串
		"updatedAt":  blob.UpdatedAt,
	})
}

func (s *Server) handlePut(w http.ResponseWriter, r *http.Request, spaceID string) {
	// 乐观锁版本从 If-Match 头来。缺省视为 0（「我认为空间还不存在」），
	// 这样第一次上传不用特意带这个头。
	expected := int64(0)
	if raw := r.Header.Get("If-Match"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			s.fail(w, http.StatusBadRequest, "bad_version", "If-Match 必须是非负整数版本号")
			return
		}
		expected = parsed
	}

	// 限长读取：先卡一层，避免超大请求把内存吃满
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxCiphertextBytes+1))
	if err != nil {
		s.fail(w, http.StatusBadRequest, "read_failed", "读取请求体失败")
		return
	}
	if len(raw) > maxCiphertextBytes {
		s.fail(w, http.StatusRequestEntityTooLarge, "too_large",
			fmt.Sprintf("密文超过上限 %d 字节", maxCiphertextBytes))
		return
	}
	if len(raw) == 0 {
		s.fail(w, http.StatusBadRequest, "empty_body", "请求体为空")
		return
	}

	// 原样当字符串存 —— 服务端不解析载荷，也不该对它做任何编解码
	next, err := s.store.Put(r.Context(), spaceID, expected, string(raw), s.now())
	if errors.Is(err, store.ErrVersionMismatch) {
		// 冲突：**不改数据**，把当前版本回给客户端好让它立刻重跑合并
		writeJSON(w, http.StatusConflict, errorBody{
			Code:    "version_conflict",
			Message: "服务端版本已变化，请拉取最新数据重新合并后再提交",
			Version: next,
		})
		return
	}
	if err != nil {
		s.log.Error("写入空间失败", "space", shortID(spaceID), "err", err)
		s.fail(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"version": next})
}

func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request, spaceID string) {
	if err := s.store.Delete(r.Context(), spaceID); err != nil {
		s.log.Error("删除空间失败", "space", shortID(spaceID), "err", err)
		s.fail(w, http.StatusInternalServerError, "internal", "服务端错误")
		return
	}
	// 幂等：不存在也算成功
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// shortID 截断空间 ID 用于日志 —— 不打印完整串，减少泄露面。
func shortID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8] + "…"
}
