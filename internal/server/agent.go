package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"l5mem/internal/agent"
)

// 给智能体用的三个入口（都在 /api/ 下，现有的 Nginx 配置不用改）：
//   POST /api/mcp          MCP（Streamable HTTP）：Claude、Cursor、Codex 等远程连接
//   GET  /api/tools.json   OpenAI 函数调用格式：GPT、DeepSeek 等兼容 OpenAI 的模型
//   GET  /api/openapi.json OpenAPI 3.1：GPTs Actions、Dify、Coze 等
//   POST /api/tool/<名字>  执行一个工具，返回给模型看的文字（函数调用程序直接转发 tool_call 用）

// inproc 在进程内调接口：复用 api() 的鉴权、参数解析和使用日志，带上原请求的令牌和调用方。
type inproc struct {
	s      *Server
	orig   *http.Request
	caller string
}

func (b *inproc) Call(op string, args map[string]any) (json.RawMessage, error) {
	body, _ := json.Marshal(args)
	r := httptest.NewRequest(http.MethodPost, "/api/v1/"+op, bytes.NewReader(body)).WithContext(b.orig.Context())
	r.Header.Set("Content-Type", "application/json")
	for _, h := range []string{"X-L5-Token", "Authorization"} {
		if v := b.orig.Header.Get(h); v != "" {
			r.Header.Set(h, v)
		}
	}
	r.Header.Set("X-L5-Caller", b.caller)
	rec := httptest.NewRecorder()
	b.s.api(rec, r)
	out := rec.Body.Bytes()
	if rec.Code == http.StatusUnauthorized {
		return nil, agent.ErrUnauthorized
	}
	if rec.Code >= 400 {
		var e apiError
		if json.Unmarshal(out, &e) == nil && e.Error != "" {
			return nil, fmt.Errorf("%s", e.Error)
		}
		return nil, fmt.Errorf("HTTP %d", rec.Code)
	}
	return json.RawMessage(bytes.TrimSpace(out)), nil
}

func agentCaller(r *http.Request, def string) string {
	if c := r.Header.Get("X-L5-Caller"); c != "" {
		return c
	}
	if c := r.URL.Query().Get("caller"); c != "" {
		return c
	}
	return def
}

func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
	case http.MethodDelete: // 客户端结束会话：我们不保存会话状态
		w.WriteHeader(http.StatusOK)
		return
	default: // 不提供服务端推送（GET 的 SSE 流）
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "MCP：请用 POST", http.StatusMethodNotAllowed)
		return
	}
	msg, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{err.Error()})
		return
	}
	m := &agent.MCP{B: &inproc{s: s, orig: r, caller: agentCaller(r, "mcp")}, Version: s.cfg.Version, CanWrite: s.authorizedWrite(r)}
	out := m.Handle(msg)
	if out == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Write(out)
}

func (s *Server) toolsJSON(w http.ResponseWriter, r *http.Request) {
	ro := r.URL.Query().Get("readonly") == "1"
	writeJSON(w, http.StatusOK, map[string]any{"tools": agent.OpenAITools(ro), "guide": agent.Guide})
}

func (s *Server) openapiJSON(w http.ResponseWriter, r *http.Request) {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	writeJSON(w, http.StatusOK, agent.OpenAPI(scheme+"://"+host, s.cfg.Version))
}

// toolCall：POST /api/tool/<工具名>，正文是模型给的参数 JSON，返回 {"text": 给模型看的结果, "is_error": 是否出错}。
// 用 OpenAI 函数调用的程序（GPT、DeepSeek……）拿到模型的 tool_call 后原样转发到这里即可，不用自己实现每个工具。
func (s *Server) toolCall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "请用 POST", http.StatusMethodNotAllowed)
		return
	}
	t := agent.Find(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/tool/"), "/"))
	if t == nil {
		writeJSON(w, http.StatusNotFound, apiError{"没有这个工具"})
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{err.Error()})
		return
	}
	text, err := agent.Invoke(&inproc{s: s, orig: r, caller: agentCaller(r, "agent")}, t, raw)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"text": err.Error(), "is_error": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"text": text, "is_error": false})
}
