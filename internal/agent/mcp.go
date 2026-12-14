package agent

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Backend 真正去调 L5 接口的那一层：stdio 模式走 socket / HTTP 客户端，服务端模式在进程内调。
type Backend interface {
	Call(op string, args map[string]any) (json.RawMessage, error)
}

// ErrUnauthorized 写操作缺令牌时 Backend 返回它（或包着它）。
var ErrUnauthorized = errors.New("写入需要令牌")

// MCP 实现 Model Context Protocol 的服务端（JSON-RPC 2.0）：tools / prompts / resources。
type MCP struct {
	B        Backend
	Version  string
	CanWrite bool // false 时不列出写工具（没有令牌的远程客户端）
}

var protocols = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcErr         `json:"error,omitempty"`
}

// Handle 处理一条消息（可以是批量数组）。通知（没有 id）不需要回复，返回 nil。
func (m *MCP) Handle(msg []byte) []byte {
	msg = bytes.TrimSpace(msg)
	if len(msg) == 0 {
		return nil
	}
	if msg[0] == '[' {
		var batch []json.RawMessage
		if err := json.Unmarshal(msg, &batch); err != nil {
			return mustJSON(rpcResp{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcErr{-32700, "解析失败：" + err.Error()}})
		}
		var outs []json.RawMessage
		for _, one := range batch {
			if r := m.Handle(one); r != nil {
				outs = append(outs, r)
			}
		}
		if len(outs) == 0 {
			return nil
		}
		return mustJSON(outs)
	}
	var q rpcReq
	if err := json.Unmarshal(msg, &q); err != nil {
		return mustJSON(rpcResp{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcErr{-32700, "解析失败：" + err.Error()}})
	}
	res, rerr := m.call(q.Method, q.Params)
	if len(q.ID) == 0 { // 通知
		return nil
	}
	out := rpcResp{JSONRPC: "2.0", ID: q.ID}
	if rerr != nil {
		out.Error = rerr
	} else {
		out.Result = res
	}
	return mustJSON(out)
}

func mustJSON(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	return bytes.TrimSpace(buf.Bytes())
}

func (m *MCP) call(method string, params json.RawMessage) (any, *rpcErr) {
	switch method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(params, &p)
		ver := protocols[0]
		for _, v := range protocols {
			if v == p.ProtocolVersion {
				ver = v
			}
		}
		instr := Guide
		if !m.CanWrite {
			instr += "\n\n（当前连接没有写入令牌，只能检索和读取，写入类工具不可用。）"
		}
		return map[string]any{
			"protocolVersion": ver,
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": false}, "prompts": map[string]any{"listChanged": false},
				"resources": map[string]any{"listChanged": false, "subscribe": false},
			},
			"serverInfo":   map[string]any{"name": "l5-memory", "title": "L5 团队长期记忆", "version": m.Version},
			"instructions": instr,
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		var list []map[string]any
		for i := range Tools {
			t := &Tools[i]
			if t.Write && !m.CanWrite {
				continue
			}
			list = append(list, map[string]any{
				"name": t.Name, "title": t.Title, "description": t.Desc, "inputSchema": t.Schema(),
				"annotations": map[string]any{"title": t.Title, "readOnlyHint": !t.Write, "destructiveHint": t.Op == "retract",
					"idempotentHint": !t.Write || t.Op == "add" || t.Op == "verify", "openWorldHint": false},
			})
		}
		return map[string]any{"tools": list}, nil
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &rpcErr{-32602, "参数错误：" + err.Error()}
		}
		t := Find(p.Name)
		if t == nil {
			return nil, &rpcErr{-32602, "没有这个工具：" + p.Name}
		}
		return m.Run(t, p.Arguments), nil
	case "prompts/list":
		return map[string]any{"prompts": []map[string]any{{"name": "l5_guide", "title": "L5 记忆使用说明",
			"description": "什么时候查记忆、什么时候写、怎么纠错。放进系统提示词，让智能体养成用记忆的习惯。"}}}, nil
	case "prompts/get":
		var p struct {
			Name string `json:"name"`
		}
		json.Unmarshal(params, &p)
		if p.Name != "l5_guide" {
			return nil, &rpcErr{-32602, "没有这个提示词：" + p.Name}
		}
		return map[string]any{"description": "L5 记忆使用说明", "messages": []map[string]any{
			{"role": "user", "content": map[string]any{"type": "text", "text": Guide}}}}, nil
	case "resources/list":
		return map[string]any{"resources": []map[string]any{{"uri": "l5://guide", "name": "guide", "title": "L5 记忆使用说明",
			"mimeType": "text/markdown"}}}, nil
	case "resources/templates/list":
		return map[string]any{"resourceTemplates": []map[string]any{{"uriTemplate": "l5://memory/{id}", "name": "memory",
			"title": "一条记忆", "mimeType": "text/plain"}}}, nil
	case "resources/read":
		var p struct {
			URI string `json:"uri"`
		}
		json.Unmarshal(params, &p)
		if p.URI == "l5://guide" {
			return map[string]any{"contents": []map[string]any{{"uri": p.URI, "mimeType": "text/markdown", "text": Guide}}}, nil
		}
		if id := strings.TrimPrefix(p.URI, "l5://memory/"); id != p.URI {
			var n int64
			if _, err := fmt.Sscan(id, &n); err == nil {
				raw, err := m.B.Call("get", map[string]any{"id": n})
				if err != nil {
					return nil, &rpcErr{-32002, err.Error()}
				}
				return map[string]any{"contents": []map[string]any{{"uri": p.URI, "mimeType": "text/plain", "text": Format("get", raw)}}}, nil
			}
		}
		return nil, &rpcErr{-32002, "没有这个资源：" + p.URI}
	case "logging/setLevel", "completion/complete":
		return map[string]any{}, nil
	}
	if strings.HasPrefix(method, "notifications/") {
		return nil, nil
	}
	return nil, &rpcErr{-32601, "不支持的方法：" + method}
}

// Run 调一个工具，返回 MCP 的 CallToolResult。工具层面的错误放在 isError 里（让模型看到并自己改正），不当成协议错误。
func (m *MCP) Run(t *Tool, raw json.RawMessage) map[string]any {
	text, err := Invoke(m.B, t, raw)
	if err != nil {
		return map[string]any{"content": []map[string]any{{"type": "text", "text": err.Error()}}, "isError": true}
	}
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
}

// Invoke 整理参数、调接口、把结果写成文字。OpenAI 函数调用的适配也用它。
func Invoke(b Backend, t *Tool, raw json.RawMessage) (string, error) {
	args, err := t.Args(raw)
	if err != nil {
		return "", err
	}
	out, err := b.Call(t.Op, args)
	if err != nil {
		if errors.Is(err, ErrUnauthorized) {
			return "", fmt.Errorf("%s 需要写入令牌：请在客户端配置 L5_TOKEN（或请求头 X-L5-Token）", t.Name)
		}
		return "", fmt.Errorf("%s 失败：%v", t.Name, err)
	}
	return Format(t.Op, out), nil
}

// ServeStdio 按 MCP 的 stdio 传输跑：一行一条 JSON-RPC 消息。
func (m *MCP) ServeStdio(r io.Reader, w io.Writer) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	for sc.Scan() {
		if out := m.Handle(sc.Bytes()); out != nil {
			if _, err := w.Write(append(out, '\n')); err != nil {
				return err
			}
		}
	}
	return sc.Err()
}
