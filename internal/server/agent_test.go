package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"l5mem/internal/store"
)

func newSrv(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "l5.db"), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(st, Config{Token: "secret", DataDir: dir, Version: "test"})
}

func rpc(t *testing.T, s *Server, token string, body string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/mcp?caller=claude-test", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func text(out map[string]any) (string, bool) {
	res, _ := out["result"].(map[string]any)
	c, _ := res["content"].([]any)
	if len(c) == 0 {
		return "", false
	}
	isErr, _ := res["isError"].(bool)
	return c[0].(map[string]any)["text"].(string), isErr
}

func TestMCPOverHTTP(t *testing.T) {
	s := newSrv(t)
	code, out := rpc(t, s, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	res := out["result"].(map[string]any)
	if code != 200 || res["protocolVersion"] != "2025-03-26" || !strings.Contains(res["instructions"].(string), "memory_search") {
		t.Fatalf("initialize: %d %v", code, out)
	}
	// 通知：202，无正文
	if code, _ := rpc(t, s, "", `{"jsonrpc":"2.0","method":"notifications/initialized"}`); code != http.StatusAccepted {
		t.Fatalf("通知应该回 202，得到 %d", code)
	}
	// 没令牌：不列写工具
	_, out = rpc(t, s, "", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	names := func(o map[string]any) string {
		var n []string
		for _, x := range o["result"].(map[string]any)["tools"].([]any) {
			n = append(n, x.(map[string]any)["name"].(string))
		}
		return strings.Join(n, ",")
	}
	if strings.Contains(names(out), "memory_add") || !strings.Contains(names(out), "memory_search") {
		t.Fatalf("无令牌时工具：%s", names(out))
	}
	// 没令牌硬调写工具：工具错误（isError），不是协议错误
	_, out = rpc(t, s, "", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"memory_add","arguments":{"topic":"x","body":"y"}}}`)
	if txt, isErr := text(out); !isErr || !strings.Contains(txt, "令牌") {
		t.Fatalf("无令牌写入应该报需要令牌：%v", out)
	}
	// 有令牌：写、查、读、核对
	_, out = rpc(t, s, "secret", `{"jsonrpc":"2.0","id":4,"method":"tools/list"}`)
	if !strings.Contains(names(out), "memory_add") {
		t.Fatal("有令牌时应该列出写工具")
	}
	_, out = rpc(t, s, "secret", `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"memory_add","arguments":{"topic":"部署/L5 端口","body":"L5 在 158 上经 Nginx 的 9110 端口对外，服务本身只听 127.0.0.1:19110","kind":"fact","tags":"部署,L5"}}}`)
	txt, isErr := text(out)
	if isErr || !strings.HasPrefix(txt, "已写入 #") {
		t.Fatalf("写入：%v", out)
	}
	_, out = rpc(t, s, "", `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"memory_search","arguments":{"q":"端口"}}}`)
	if txt, _ := text(out); !strings.Contains(txt, "#1 [事实] 部署/L5 端口") || !strings.Contains(txt, "标签：部署、L5") {
		t.Fatalf("检索：%s", txt)
	}
	_, out = rpc(t, s, "secret", `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"memory_verify","arguments":{"id":"1","note":"看了 nginx 配置"}}}`)
	if txt, isErr := text(out); isErr || !strings.Contains(txt, "已核对 #1") {
		t.Fatalf("核对：%v", out)
	}
	_, out = rpc(t, s, "", `{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"memory_get","arguments":{"id":1}}}`)
	if txt, _ := text(out); !strings.Contains(txt, "写入者：claude-test") || !strings.Contains(txt, "看了 nginx 配置") {
		t.Fatalf("读取：%s", txt)
	}
	// 缺必填参数：工具错误
	_, out = rpc(t, s, "", `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"memory_search","arguments":{}}}`)
	if txt, isErr := text(out); !isErr || !strings.Contains(txt, "缺少参数 q") {
		t.Fatalf("缺参数：%v", out)
	}
	// 资源、提示词、批量、未知方法
	_, out = rpc(t, s, "", `{"jsonrpc":"2.0","id":10,"method":"resources/read","params":{"uri":"l5://memory/1"}}`)
	if !strings.Contains(mustS(out), "部署/L5 端口") {
		t.Fatalf("资源：%v", out)
	}
	_, out = rpc(t, s, "", `{"jsonrpc":"2.0","id":11,"method":"prompts/get","params":{"name":"l5_guide"}}`)
	if !strings.Contains(mustS(out), "什么时候写") {
		t.Fatalf("提示词：%v", out)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/mcp", strings.NewReader(`[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","method":"notifications/x"},{"jsonrpc":"2.0","id":2,"method":"nope"}]`))
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	var batch []map[string]any
	json.Unmarshal(w.Body.Bytes(), &batch)
	if len(batch) != 2 || batch[1]["error"] == nil {
		t.Fatalf("批量：%s", w.Body.String())
	}
}

func TestToolsAndOpenAPI(t *testing.T) {
	s := newSrv(t)
	for _, path := range []string{"/api/tools.json", "/api/tools.json?readonly=1", "/api/openapi.json"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Host = "192.168.1.158:9110"
		s.mux.ServeHTTP(w, r)
		body := w.Body.String()
		if w.Code != 200 {
			t.Fatalf("%s: %d", path, w.Code)
		}
		switch path {
		case "/api/tools.json":
			if !strings.Contains(body, `"name":"memory_add"`) || !strings.Contains(body, `"parameters"`) {
				t.Fatalf("tools.json: %s", body[:200])
			}
		case "/api/tools.json?readonly=1":
			if strings.Contains(body, `"name":"memory_add"`) {
				t.Fatal("只读工具清单不该有写工具")
			}
		default:
			if !strings.Contains(body, `"url":"http://192.168.1.158:9110"`) || !strings.Contains(body, `"/api/v1/search"`) ||
				!strings.Contains(body, `"operationId":"memory_search"`) {
				t.Fatalf("openapi: %s", body[:300])
			}
		}
	}
	// OpenAPI 描述的接口确实能用 POST JSON 调（GPTs Actions 就是这么调的）
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/mind", strings.NewReader(`{"limit":5}`)))
	if w.Code != 200 {
		t.Fatalf("POST mind 不需要令牌：%d %s", w.Code, w.Body.String())
	}
}

func mustS(o map[string]any) string { b, _ := json.Marshal(o); return string(b) }

func TestToolCallEndpoint(t *testing.T) {
	s := newSrv(t)
	call := func(name, body, token string) map[string]any {
		r := httptest.NewRequest(http.MethodPost, "/api/tool/"+name, strings.NewReader(body))
		r.Header.Set("X-L5-Caller", "deepseek")
		if token != "" {
			r.Header.Set("X-L5-Token", token)
		}
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
	if out := call("memory_add", `{"topic":"a","body":"b"}`, ""); out["is_error"] != true {
		t.Fatalf("无令牌写入应报错：%v", out)
	}
	if out := call("memory_add", `{"topic":"偏好/语言","body":"用户希望用简体中文回答"}`, "secret"); out["is_error"] != false {
		t.Fatalf("写入：%v", out)
	}
	out := call("memory_search", `{"q":"简体中文"}`, "")
	if !strings.Contains(out["text"].(string), "偏好/语言") {
		t.Fatalf("检索：%v", out)
	}
	e, _ := s.st.Get(1)
	if e.Caller != "deepseek" {
		t.Fatalf("调用方应该是 deepseek，得到 %s", e.Caller)
	}
}

func TestPersonTools(t *testing.T) {
	s := newSrv(t)
	s.st.AddAliases([]string{"鲍威尔", "Jerome Powell"})
	rpc(t, s, "secret", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"memory_add","arguments":{"topic":"人物/鲍威尔","body":"鲍威尔：美联储主席\n总评：数据依赖，倾向晚降息","kind":"judgment","tags":["人物画像","鲍威尔"]}}}`)
	rpc(t, s, "secret", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"memory_add","arguments":{"topic":"人物/鲍威尔/预判/12月不降息","body":"12 月维持利率","kind":"judgment","unverified":true,"tags":["假设","人物预判","鲍威尔"]}}}`)
	_, out := rpc(t, s, "", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"memory_person","arguments":{"name":"Jerome Powell"}}}`)
	if txt, isErr := text(out); isErr || !strings.Contains(txt, "鲍威尔（Jerome Powell） 画像 #1") || !strings.Contains(txt, "预判/12月不降息") || !strings.Contains(txt, "待见分晓") {
		t.Fatalf("person：%s", txt)
	}
	_, out = rpc(t, s, "", `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"memory_persons","arguments":{}}}`)
	if txt, _ := text(out); !strings.Contains(txt, "鲍威尔 #1") || !strings.Contains(txt, "1 条预判待见分晓") || !strings.Contains(txt, "数据依赖") {
		t.Fatalf("persons：%s", txt)
	}
	_, out = rpc(t, s, "", `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"memory_person","arguments":{"name":"查无此人"}}}`)
	if _, isErr := text(out); !isErr {
		t.Fatalf("没有的人应该报错：%v", out)
	}
}

func TestScanRetagHTTP(t *testing.T) {
	s := newSrv(t)
	do := func(method, path, body, token string) (int, map[string]any) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			r.Header.Set("X-L5-Token", token)
		}
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	do("POST", "/api/v1/add", `{"topic":"旧事","body":"一条只有一个标签的老记忆，内容写得还算完整","tags":["英伟达"]}`, "secret")
	code, out := do("GET", "/api/v1/scan?issue=标签少&max_tags=1", "", "")
	if code != 200 || len(out["items"].([]any)) != 1 {
		t.Fatalf("scan：%d %v", code, out)
	}
	if code, _ := do("POST", "/api/v1/retag", `{"id":1,"add":["芯片"]}`, ""); code != 401 {
		t.Fatalf("没令牌改标签应该 401，得到 %d", code)
	}
	code, out = do("POST", "/api/v1/retag", `{"edits":[{"id":1,"add":["芯片","出口管制"]}]}`, "secret")
	if code != 200 || !strings.Contains(mustS(out), `"changed":true`) {
		t.Fatalf("retag：%d %v", code, out)
	}
	_, out = do("GET", "/api/v1/quality", "", "")
	if out["total"].(float64) != 1 || out["issues"].(map[string]any)["标签少"].(float64) != 0 || out["issues"].(map[string]any)["无出处"].(float64) != 1 {
		t.Fatalf("quality：%v", out)
	}
	_, out = do("GET", "/api/v1/history?topic=旧&limit=10", "", "")
	if len(out["entries"].([]any)) != 1 || out["next"].(float64) != 0 {
		t.Fatalf("history：%v", out)
	}
}
