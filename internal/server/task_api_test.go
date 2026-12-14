package server

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTaskAPI(t *testing.T) {
	s := newSrv(t)
	call := func(method, path, caller, body string, token bool) (int, string) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if caller != "" {
			r.Header.Set("X-L5-Caller", caller)
		}
		if token {
			r.Header.Set("X-L5-Token", "secret")
		}
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	if c, _ := call("POST", "/api/v1/task_add", "infocollector", `{"title":"x"}`, false); c != 401 {
		t.Fatalf("发布任务要令牌：%d", c)
	}
	c, b := call("POST", "/api/v1/task_add", "infocollector", `{"title":"整理热点","assignee":"hermes","payload":{"n":5}}`, true)
	if c != 200 || !strings.Contains(b, `"assignee_seen":false`) || !strings.Contains(b, `"payload":{"n":5}`) {
		t.Fatalf("add %d %s", c, b)
	}
	// 通过 MCP 工具领取（智能体的用法）
	_, out := rpc(t, s, "secret", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"task_claim","arguments":{}}}`)
	txt, _ := text(out)
	if !strings.Contains(txt, "现在没有可领的任务") { // rpc 的调用方是 claude-test，不是 hermes
		t.Fatalf("别人不该领到点名任务：%s", txt)
	}
	c, b = call("POST", "/api/v1/task_claim", "hermes", `{}`, true)
	if c != 200 || !strings.Contains(b, `"claimed_by":"hermes"`) {
		t.Fatalf("claim %d %s", c, b)
	}
	c, b = call("POST", "/api/v1/task_done", "hermes", `{"id":1,"result":"见 #12"}`, true)
	if c != 200 || !strings.Contains(b, `"status":"done"`) {
		t.Fatalf("done %d %s", c, b)
	}
	c, b = call("POST", "/api/v1/task_done", "hermes", `{"id":1,"result":"again"}`, true)
	if c != 409 {
		t.Fatalf("重复交付应 409：%d %s", c, b)
	}
	c, b = call("GET", "/api/v1/tasks?mine=1", "infocollector", "", false)
	if c != 200 || !strings.Contains(b, `"done":1`) {
		t.Fatalf("list %d %s", c, b)
	}
	_, out = rpc(t, s, "secret", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"task_list","arguments":{"status":"done"}}}`)
	txt, _ = text(out)
	if !strings.Contains(txt, "【已完成】整理热点") || !strings.Contains(txt, "结果：见 #12") {
		t.Fatalf("task_list 文字：%s", txt)
	}
	_, out = rpc(t, s, "secret", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"task_publish","arguments":{"title":"帮我查 Qwen4 显存","assignee":"nobody"}}}`)
	txt, _ = text(out)
	if !strings.Contains(txt, "从没见过 nobody") {
		t.Fatalf("task_publish 文字：%s", txt)
	}
}
