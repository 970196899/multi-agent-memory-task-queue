package store

import (
	"fmt"
	"testing"
)

// 验收：查询里混进一个库里根本没有的词时，别的词命中的条目仍要能过 0.3。
// （以前 df=0 的词权重最大（log(1+N)），自己一条也匹配不上，只把分母撑大——新模型、新产品名
// 这种最该用的具体词一进查询，整次就可能返回空。）
func TestRelevanceIgnoresUnknownTerms(t *testing.T) {
	s := newTest(t)
	// 「qwen」在 30 条里都有（权重低，和「AI」一样是泛词），目标观点只在其中一条。
	for i := 0; i < 30; i++ {
		kind, topic := "fact", fmt.Sprintf("qwen 新闻%d", i)
		if i == 7 {
			kind, topic = "judgment", "qwen 写代码"
		}
		mustAdd(t, s, AddInput{Kind: kind, Topic: topic, Body: "qwen 本地部署的体验记录：写代码、跑测试都还行",
			Tags: []string{"观点"}, Caller: "claude-code"})
	}
	// 只查已知词：能找到，相关度 1。
	r, err := s.Search(SearchOpts{Q: "qwen", Limit: 5, Kind: "opinion", MinRel: 0.3, NoCache: true, Explain: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Hits) == 0 {
		t.Fatal("只查已知词应该能找到那条观点")
	}
	// 混进两个库里没有的新词：目标条目仍要过 0.3。
	r, err = s.Search(SearchOpts{Q: "qwen zzznewmodel zzznewproduct", Limit: 5, Kind: "opinion",
		MinRel: 0.3, NoCache: true, Explain: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Hits) == 0 {
		t.Fatalf("混进一个库里没有的词后不该整次返回空：routes=%v hits=%d", r.Routes, len(r.Hits))
	}
	if rel := r.Hits[0].Relevance; rel < 0.3 {
		t.Fatalf("已知词命中后相关度应 ≥0.3，实际 %.3f", rel)
	}
	// 全是库里没有的词：一条都不该返回（这种查询本来就没有信号）。
	r, err = s.Search(SearchOpts{Q: "zzznewmodel zzznewproduct", Limit: 5, MinRel: 0.3, NoCache: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Hits) != 0 {
		t.Fatalf("全是库里没有的词时不该有命中：%d 条", len(r.Hits))
	}
}

func TestRelevanceCalibration(t *testing.T) {
	s := newTest(t)
	for i := 0; i < 300; i++ {
		mustAdd(t, s, AddInput{Kind: "fact", Topic: fmt.Sprintf("新闻%d", i), Body: fmt.Sprintf("AI 公司第 %d 条新闻：模型发布、融资、产品更新，研究团队发布报告", i), Tags: []string{"x", "线索"}, Caller: "hermes", Unverified: i%2 == 0})
	}
	mustAdd(t, s, AddInput{Kind: "fact", Topic: "密码学事件", Body: "2026-11-29 X 上热议：Anthropic 工程师分享 CIRG 官网，21 名密码学家组成，任务是就加密算法被攻破如何披露并通知受影响方给建议", Tags: []string{"x", "线索", "密码学"}, Caller: "hermes", Unverified: true})
	mustAdd(t, s, AddInput{Kind: "lesson", Topic: "gh1123 星数硬错误教训", Body: "cron 初版队列把搜索页读数当 star，13 条出错。规矩：队列落盘后必须逐仓实读星数", Tags: []string{"gh", "star", "质量"}, Caller: "hermes"})
	mustAdd(t, s, AddInput{Kind: "judgment", Topic: "AI 写代码", Body: "用户认为：AI 写代码适合做原型和小游戏，vibe coding 出来的东西上生产前必须有人 review，质量不稳定", Tags: []string{"观点", "AI编程"}, Caller: "claude-code"})
	mustAdd(t, s, AddInput{Kind: "principle", Topic: "自托管原则", Body: "自托管的服务一律走反向代理自动签 TLS 证书，不手动管理证书；部署脚本要能一键重来", Tags: []string{"运维", "自托管"}, Caller: "claude-code"})
	mustAdd(t, s, AddInput{Kind: "fact", Topic: "部署/177 8821 独立视频输入适配", Body: "177 上 8821 端口的视频输入服务已部署，适配独立输入", Tags: []string{"部署"}, Caller: "hermes"})
	mustAdd(t, s, AddInput{Kind: "fact", Topic: "ai-vuln-panel", Body: "Anthropic 开源漏洞披露面板：并行 Claude 扫描器扫出数千真实漏洞", Tags: []string{"x", "线索", "安全"}, Caller: "hermes", Unverified: true})
	mustAdd(t, s, AddInput{Kind: "judgment", Topic: "人物/鲍威尔/预判", Body: "鲍威尔 12 月维持利率", Tags: []string{"假设"}, Caller: "infocollector", Unverified: true})
	qs := []string{"密码学 加密 后量子 安全 研究 披露", "AI 写代码 生产 质量 vibe coding 游戏", "自托管 服务器 部署 运维 证书 TLS", "AI 生成 内容 审查 人类 review 生产管线"}
	for _, q := range qs {
		for _, kind := range []string{"", "opinion"} {
			r, err := s.Search(SearchOpts{Q: q, Limit: 5, Kind: kind, NoCache: true, Explain: true})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("== %s [%s] routes=%v", q, kind, r.Routes)
			for _, h := range r.Hits {
				t.Logf("   #%d %-9s rel=%.2f score=%.3f %s", h.ID, h.Kind, h.Relevance, h.Score, h.Topic)
			}
		}
	}
	r, _ := s.Search(SearchOpts{Q: qs[0], Kind: "opinion", MinRel: 0.3, NoCache: true})
	if len(r.Hits) != 0 {
		t.Fatalf("观点类里没有密码学相关的，应该返回空，得到 %d 条", len(r.Hits))
	}
	r, _ = s.Search(SearchOpts{Q: qs[1], Kind: "principle,judgment,decision,lesson", MinRel: 0.3, NoCache: true, ExcludeWriters: []string{"infocollector"}})
	if len(r.Hits) == 0 || r.Hits[0].Topic != "AI 写代码" {
		t.Fatalf("应该找到用户关于 AI 写代码的观点：%+v", r.Hits)
	}
	r, _ = s.Search(SearchOpts{Q: "密码学 披露", Verified: "only", NoCache: true})
	for _, h := range r.Hits {
		if !h.Verified {
			t.Fatalf("verified=only 不该返回未核实的 #%d", h.ID)
		}
	}
	r, _ = s.Search(SearchOpts{Kind: "opinion", Limit: 50, NoCache: true, Writers: []string{"claude-code"}})
	if len(r.Hits) != 2 {
		t.Fatalf("只按类型 + 写入方列：应该 2 条，得到 %d", len(r.Hits))
	}
}
