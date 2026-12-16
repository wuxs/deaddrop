package api

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/wuxs/deaddrop/internal/store"
)

// newTestServer 起一个用临时 SQLite 的测试服务。
func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	// 测试时日志静音，避免刷屏；生产走 stderr
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	ts := httptest.NewServer(New(st, quiet).Routes())
	t.Cleanup(ts.Close)
	return ts
}

const testSpace = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func doPut(t *testing.T, ts *httptest.Server, space string, version *int64, body []byte) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, ts.URL+"/api/blob/"+space, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	if version != nil {
		req.Header.Set("If-Match", strconv.FormatInt(*version, 10))
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func doGet(t *testing.T, ts *httptest.Server, space string) (*http.Response, map[string]any) {
	t.Helper()
	resp, err := ts.Client().Get(ts.URL + "/api/blob/" + space)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close() })

	var decoded map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&decoded)
	return resp, decoded
}

func TestPutThenGet(t *testing.T) {
	ts := newTestServer(t)
	payload := []byte("encrypted-blob-bytes")

	resp := doPut(t, ts, testSpace, nil, payload)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("首次 PUT 应 200，实际 %d", resp.StatusCode)
	}

	getResp, body := doGet(t, ts, testSpace)
	if getResp.StatusCode != http.StatusOK {
		t.Fatalf("GET 应 200，实际 %d", getResp.StatusCode)
	}
	if body["version"].(float64) != 1 {
		t.Errorf("首次写入后版本应为 1，实际 %v", body["version"])
	}

	// **回归**：客户端传的是 base64 字符串，服务端必须原样返回，
	// 不能做任何编解码。曾经用 BLOB 列存，Go 的 json 对 []byte 会自动
	// base64 一次，导致取回的东西与上传的不是同一串，客户端解密全失败。
	got, ok := body["ciphertext"].(string)
	if !ok {
		t.Fatalf("ciphertext 应为字符串，实际 %T", body["ciphertext"])
	}
	if got != string(payload) {
		t.Errorf("密文往返被改动了：期望 %q，实际 %q", payload, got)
	}
}

// 用真实形态的 base64 密文（含 + / = 等字符）走一遍，确保没有被转义或再编码。
func TestCiphertextRoundTripsVerbatim(t *testing.T) {
	ts := newTestServer(t)
	// 模拟客户端产物：base64(IV||密文)，带 base64 常见字符
	payload := []byte("J/1qdMCw1KsLWileYWipF/OJrFOwAvO8OAJoi02cGlQgvnxhbMaegfeLkbeD+abc==")

	if resp := doPut(t, ts, testSpace, nil, payload); resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT 应成功，实际 %d", resp.StatusCode)
	}

	_, body := doGet(t, ts, testSpace)
	got, _ := body["ciphertext"].(string)
	if got != string(payload) {
		t.Errorf("密文被改动了：\n期望 %q\n实际 %q", payload, got)
	}
	if len(got) != len(payload) {
		t.Errorf("长度变了：期望 %d，实际 %d（多一次编解码的迹象）", len(payload), len(got))
	}
}

func TestGetMissingReturns404(t *testing.T) {
	ts := newTestServer(t)
	resp, body := doGet(t, ts, testSpace)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("不存在的空间应 404，实际 %d", resp.StatusCode)
	}
	if body["code"] != "not_found" {
		t.Errorf("错误码应为 not_found，实际 %v", body["code"])
	}
}

// 乐观锁是这套设计的核心：加密后服务端看不到 updatedAt，
// 冲突合并只能在客户端做，服务端必须如实报冲突且**不改数据**。
func TestOptimisticLockConflict(t *testing.T) {
	ts := newTestServer(t)

	if resp := doPut(t, ts, testSpace, nil, []byte("v1")); resp.StatusCode != http.StatusOK {
		t.Fatalf("首次 PUT 应成功，实际 %d", resp.StatusCode)
	}

	// 用过期版本号（基于 0，但服务端已是 1）提交 → 必须 409
	stale := int64(0)
	resp := doPut(t, ts, testSpace, &stale, []byte("stale-write"))
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("过期版本应 409，实际 %d", resp.StatusCode)
	}

	var conflict map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&conflict)
	if conflict["code"] != "version_conflict" {
		t.Errorf("错误码应为 version_conflict，实际 %v", conflict["code"])
	}
	// 冲突时要回当前版本，客户端才能立刻基于它重跑合并
	if conflict["version"].(float64) != 1 {
		t.Errorf("冲突响应应带当前版本 1，实际 %v", conflict["version"])
	}

	// 关键：冲突的写入绝不能落库
	_, body := doGet(t, ts, testSpace)
	if body["ciphertext"].(string) != "v1" {
		t.Errorf("冲突写入不该改数据，期望 v1，实际 %q", body["ciphertext"])
	}

	// 用正确版本号提交 → 成功，版本递增
	correct := int64(1)
	if resp := doPut(t, ts, testSpace, &correct, []byte("v2")); resp.StatusCode != http.StatusOK {
		t.Fatalf("正确版本应成功，实际 %d", resp.StatusCode)
	}
	_, after := doGet(t, ts, testSpace)
	if after["version"].(float64) != 2 {
		t.Errorf("第二次写入后版本应为 2，实际 %v", after["version"])
	}
}

func TestPutWithExplicitZeroOnExistingConflicts(t *testing.T) {
	ts := newTestServer(t)
	doPut(t, ts, testSpace, nil, []byte("v1"))

	// 显式传 0 表示「我认为空间不存在」，但它已存在 → 冲突
	zero := int64(0)
	if resp := doPut(t, ts, testSpace, &zero, []byte("x")); resp.StatusCode != http.StatusConflict {
		t.Fatalf("显式 0 版本对已存在空间应 409，实际 %d", resp.StatusCode)
	}
}

func TestSpacesAreIsolated(t *testing.T) {
	ts := newTestServer(t)
	spaceA := strings.Repeat("a", 64)
	spaceB := strings.Repeat("b", 64)

	doPut(t, ts, spaceA, nil, []byte("data-A"))
	doPut(t, ts, spaceB, nil, []byte("data-B"))

	_, bodyA := doGet(t, ts, spaceA)
	if bodyA["ciphertext"].(string) != "data-A" {
		t.Errorf("空间 A 的内容被串了：%q", bodyA["ciphertext"])
	}

	_, bodyB := doGet(t, ts, spaceB)
	if bodyB["ciphertext"].(string) != "data-B" {
		t.Errorf("空间 B 的内容被串了：%q", bodyB["ciphertext"])
	}
}

func TestDeleteIsIdempotent(t *testing.T) {
	ts := newTestServer(t)
	doPut(t, ts, testSpace, nil, []byte("data"))

	req, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/blob/"+testSpace, nil)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("删除应 200，实际 %d", resp.StatusCode)
	}

	// 删完再取应 404
	if getResp, _ := doGet(t, ts, testSpace); getResp.StatusCode != http.StatusNotFound {
		t.Errorf("删除后应 404，实际 %d", getResp.StatusCode)
	}

	// 重复删除不该报错（客户端重试友好）
	req2, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/blob/"+testSpace, nil)
	resp2, err := ts.Client().Do(req2)
	if err != nil {
		t.Fatalf("重复删除失败: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Errorf("重复删除应幂等返回 200，实际 %d", resp2.StatusCode)
	}
}

func TestRejectsInvalidSpaceID(t *testing.T) {
	ts := newTestServer(t)
	cases := []struct {
		name string
		url  string
	}{
		{"空 ID", ts.URL + "/api/blob/"},
		{"超长 ID", ts.URL + "/api/blob/" + strings.Repeat("x", maxSpaceIDLen+1)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPut, tc.url, strings.NewReader("x"))
			resp, err := ts.Client().Do(req)
			if err != nil {
				t.Fatalf("请求失败: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("应 400，实际 %d", resp.StatusCode)
			}
		})
	}
}

func TestRejectsEmptyAndOversizedBody(t *testing.T) {
	ts := newTestServer(t)

	if resp := doPut(t, ts, testSpace, nil, nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("空请求体应 400，实际 %d", resp.StatusCode)
	}

	// 超过上限的载荷必须被拒 —— 否则一个请求就能把磁盘写满
	huge := bytes.Repeat([]byte("x"), maxCiphertextBytes+1024)
	if resp := doPut(t, ts, testSpace, nil, huge); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("超大载荷应 413，实际 %d", resp.StatusCode)
	}
}

func TestRejectsBadVersionHeader(t *testing.T) {
	ts := newTestServer(t)
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/blob/"+testSpace, strings.NewReader("x"))
	req.Header.Set("If-Match", "not-a-number")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("非法版本号应 400，实际 %d", resp.StatusCode)
	}
}

func TestMethodNotAllowed(t *testing.T) {
	ts := newTestServer(t)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/blob/"+testSpace, strings.NewReader("x"))
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST 应 405，实际 %d", resp.StatusCode)
	}
}

// 错误响应不该回显收到的载荷 —— 虽然服务端只拿到密文，
// 但把请求体原样回显是个坏习惯（日志/代理会记下它）。
func TestErrorBodyDoesNotEchoPayload(t *testing.T) {
	ts := newTestServer(t)
	secret := "SENSITIVE-PAYLOAD-MARKER"
	huge := append([]byte(secret), bytes.Repeat([]byte("x"), maxCiphertextBytes+1024)...)

	resp := doPut(t, ts, testSpace, nil, huge)
	raw, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(raw), secret) {
		t.Error("错误响应里回显了请求体内容")
	}
}
