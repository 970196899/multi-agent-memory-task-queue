package store

import (
	"sort"
	"strings"
	"testing"
)

func TestExtractFacets(t *testing.T) {
	cases := []struct {
		text string
		want []string
		not  []string
	}{
		{"RTX 5090 首发价一万出头，现在涨到 3 万以上", []string{"价位:1万-3万", "价位:3万-10万"}, nil},
		{"主人的年薪也就 10 万", []string{"价位:10万-30万"}, nil},
		{"这条视频 20 万播放", nil, []string{"价位:10万-30万"}},
		{"售价 $1,999，约合人民币", []string{"价位:1万-3万"}, nil},
		{"RTX 5090 能魔改成 96G 显存", []string{"容量:96-128G"}, nil},
		{"5G 网络覆盖全国", nil, []string{"容量:8G及以下"}},
		{"Mac Studio 512GB 统一内存", []string{"容量:384-512G"}, nil},
		{"Qwen4-35B-A3B 开源", []string{"参数:10-40B"}, []string{"参数:4B以下"}},
		{"MiniMax M4 有 2.74 万亿参数", []string{"参数:1T以上"}, nil},
		{"融资 $5B，训练用了 1.8B tokens", nil, []string{"参数:4-10B", "参数:4B以下"}},
		{"韩国 DRAM 出口涨 595%", []string{"涨跌:大涨"}, nil},
		{"存储股跌 47%", []string{"涨跌:大跌"}, nil},
		{"渠道价下降 8%", []string{"涨跌:下跌"}, nil},
	}
	for _, c := range cases {
		got := ExtractFacets(c.text)
		has := map[string]bool{}
		for _, g := range got {
			has[g] = true
		}
		for _, w := range c.want {
			if !has[w] {
				t.Errorf("%q：应该有 %s，实际 %v", c.text, w, got)
			}
		}
		for _, w := range c.not {
			if has[w] {
				t.Errorf("%q：不该有 %s，实际 %v", c.text, w, got)
			}
		}
	}
}

// 你说的那条思路：5090 降价 → 5090 首发一万多、现在三万多 → 5090 能改 96G → 96G 想到 RTX Pro 6000 够买辆车
// → 车的价格 → 年薪差不多 → 工作还没着落。
func TestWanderChain(t *testing.T) {
	s := newTest(t)
	a := mustAdd(t, s, AddInput{Topic: "5090 降价", Body: "RTX 5090 部分渠道开始降价，渠道价下降 8%", Tags: []string{"RTX 5090", "降价"}})
	b := mustAdd(t, s, AddInput{Topic: "5090 价格", Body: "RTX 5090 首发价一万出头，现在涨到 3 万以上", Tags: []string{"RTX 5090", "显卡价格"}})
	c := mustAdd(t, s, AddInput{Topic: "5090 魔改", Body: "RTX 5090 可以魔改成 96G 显存，跑大模型", Tags: []string{"RTX 5090", "魔改", "96G显存"}})
	d := mustAdd(t, s, AddInput{Topic: "RTX Pro 6000", Body: "RTX Pro 6000 是 96G 显存的专业卡，售价约 8 万元，够买一辆小汽车", Tags: []string{"RTX Pro 6000", "96G显存"}})
	e := mustAdd(t, s, AddInput{Topic: "小汽车价格", Body: "入门小汽车落地大概 7 万元", Tags: []string{"小汽车"}})
	f := mustAdd(t, s, AddInput{Topic: "主人的收入", Body: "主人的年薪大概 9 万", Tags: []string{"主人", "工作"}})
	g := mustAdd(t, s, AddInput{Topic: "主人找工作", Body: "主人的新工作还没着落", Tags: []string{"主人", "工作", "找工作"}})
	for i := 0; i < 6; i++ { // 一些不相干的记忆，免得每个标签都显得稀有
		mustAdd(t, s, AddInput{Topic: "杂项" + itoaT(i), Body: "今天的天气记录 " + itoaT(i), Tags: []string{"天气"}})
	}
	_ = a

	r, err := s.Wander(WanderOpts{ID: a, Steps: 8, Paths: 1, Greedy: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Paths) != 1 {
		t.Fatalf("应该有一条路线：%+v", r)
	}
	p := r.Paths[0]
	t.Log(p.Line)
	var ids []int64
	rels := map[string]bool{}
	for _, st := range p.Steps {
		ids = append(ids, st.ID)
		if st.Via != nil {
			rels[st.Via.Rel] = true
		}
	}
	_, _ = b, e // 贪心会抄近路：可以不经过「首发价」「小汽车」这两条
	for _, want := range []int64{c, d, f, g} {
		if !contains(ids, want) {
			t.Errorf("路线应该走到 #%d：%s", want, p.Line)
		}
	}
	if !rels["facet"] && !rels["facet_near"] {
		t.Errorf("应该有一步是靠价位连过去的：%s", p.Line)
	}
	seen := map[int64]bool{}
	for _, id := range ids {
		if seen[id] {
			t.Fatalf("同一条记忆走了两次：%s", p.Line)
		}
		seen[id] = true
	}
	// 同样的起点、贪心：结果稳定
	r2, _ := s.Wander(WanderOpts{ID: a, Steps: 8, Paths: 1, Greedy: true})
	if r2.Paths[0].Line != p.Line {
		t.Fatalf("贪心模式结果应该一样：\n%s\n%s", p.Line, r2.Paths[0].Line)
	}
	// 从检索出发也行；随机模式几条路线
	r3, err := s.Wander(WanderOpts{Q: "5090", Steps: 4, Paths: 3, Seed: 42})
	if err != nil || len(r3.Paths) == 0 {
		t.Fatalf("从检索出发：%v %+v", err, r3)
	}
}

func itoaT(i int) string { return string(rune('a' + i)) }

func TestTagLinksAndSynonymsInWanderAndRelate(t *testing.T) {
	s := newTest(t)
	x := mustAdd(t, s, AddInput{Topic: "5090 到货", Body: "RTX 5090 到货了", Tags: []string{"RTX 5090"}})
	y := mustAdd(t, s, AddInput{Topic: "4090 二手", Body: "二手 RTX 4090 还很抢手", Tags: []string{"RTX 4090", "二手"}})
	mustAdd(t, s, AddInput{Topic: "4090 二手 2", Body: "二手 4090 矿卡要小心", Tags: []string{"RTX 4090", "矿卡"}})
	for i := 0; i < 5; i++ {
		mustAdd(t, s, AddInput{Topic: "杂项" + itoaT(i), Body: "其他 " + itoaT(i), Tags: []string{"其他"}})
	}
	if _, err := s.AddTagLink("RTX 5090", "显卡", "is_a", "t"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTagLink("RTX 4090", "显卡", "上位", "t"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTagLink("显卡", "RTX 5090", "is_a", "t"); err == nil {
		t.Fatal("成环应该报错")
	}
	if _, err := s.AddTagLink("显卡", "显卡", "similar", "t"); err == nil {
		t.Fatal("自己连自己应该报错")
	}
	r, err := s.Wander(WanderOpts{ID: x, Steps: 2, Paths: 1, Greedy: true})
	if err != nil {
		t.Fatal(err)
	}
	st := r.Paths[0].Steps
	if len(st) < 2 || st[1].ID != y && st[1].Via.Rel != "sibling" {
		t.Fatalf("5090 应该经「同属显卡」走到 4090：%s", r.Paths[0].Line)
	}
	if st[1].Via.Rel != "sibling" {
		t.Fatalf("关系应该是 sibling：%+v", st[1].Via)
	}
	// 搜「显卡」：上位词下钻，标签点查带出 5090、4090
	sr, _ := s.Search(SearchOpts{Q: "显卡", Limit: 10})
	if !contains(hitIDs(sr), x) || !contains(hitIDs(sr), y) {
		t.Fatalf("搜上位词应该带出下位标签的记忆：%v", hitIDs(sr))
	}
	ls, _ := s.TagLinks("显卡", 10)
	if len(ls) != 2 {
		t.Fatalf("显卡应该有两条关系：%+v", ls)
	}
	if n, _ := s.RemoveTagLink("RTX 4090", "显卡", ""); n != 1 {
		t.Fatalf("应该删掉一条，实际 %d", n)
	}

	// 同义词组：降价 / 价格回落 在联想里算同一个标签
	p := mustAdd(t, s, AddInput{Topic: "内存降价", Body: "DDR5 内存开始降价", Tags: []string{"降价", "内存"}})
	q := mustAdd(t, s, AddInput{Topic: "硬盘价格回落", Body: "SSD 价格回落", Tags: []string{"价格回落", "硬盘"}})
	rel, _, _ := s.Relate(p, 5)
	if containsRel(rel, q) {
		t.Fatal("还没建同义组时不该联想到")
	}
	if _, err := s.AddAliases([]string{"降价", "价格回落"}); err != nil {
		t.Fatal(err)
	}
	rel, _, _ = s.Relate(p, 5)
	if !containsRel(rel, q) {
		t.Fatalf("建了同义组后应该联想到：%+v", rel)
	}
	// 关系挂在组上：给「降价」连的对立，「价格回落」也有
	if _, err := s.AddTagLink("降价", "涨价", "opposite", "t"); err != nil {
		t.Fatal(err)
	}
	var rs []string
	for _, e := range s.edgesOf("价格回落") {
		rs = append(rs, e.Rel+":"+e.To)
	}
	sort.Strings(rs)
	if strings.Join(rs, ",") != "opposite:涨价" {
		t.Fatalf("价格回落应该继承降价的对立关系：%v", rs)
	}
}

func containsRel(rs []Related, id int64) bool {
	for _, r := range rs {
		if r.ID == id {
			return true
		}
	}
	return false
}
