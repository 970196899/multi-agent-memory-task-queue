package store

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestScanQualityRetag(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(filepath.Join(dir, "l5.db"), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	long := "这是一条正文足够长的记忆，用来测试体检功能是否正常工作。"
	var thin []int64
	for i := 0; i < 2500; i++ { // 超过一个翻页块（2000）
		in := AddInput{Topic: fmt.Sprintf("测试/%04d", i), Body: fmt.Sprintf("%s 第 %d 条", long, i), Kind: "judgment", Caller: "hermes"}
		switch i % 5 {
		case 0: // 只有机器标签：算无标签
			in.Tags = []string{"InfoCollector,ic-event-" + fmt.Sprint(i)}
		case 1:
			in.Tags = []string{"英伟达"}
		default:
			in.Tags = []string{"英伟达,芯片管制"}
		}
		r, err := st.Add(in)
		if err != nil {
			t.Fatal(err)
		}
		if i%5 <= 1 {
			thin = append(thin, r.ID)
		}
	}
	if r, _ := st.Add(AddInput{Topic: "空meta", Body: "没有 meta 的一条，改标签不能崩", Kind: "fact", Caller: "x"}); r != nil {
		if res, err := st.Retag([]TagEdit{{ID: r.ID, Add: []string{"补"}}}, "t"); err != nil || !res[0].Changed {
			t.Fatalf("空 meta 改标签：%v %+v", err, res)
		}
		st.Retract(r.ID, "测试完撤掉", "t")
	}
	if _, err := st.Add(AddInput{Topic: "", Body: "太短", Kind: "fact", Tags: []string{"a,b"}, Caller: "bot2"}); err != nil {
		t.Fatal(err)
	}

	// 翻页扫完全库：有意义标签 ≤1 的正好是 thin 那些
	var got []int64
	var after int64
	pages := 0
	for {
		r, err := st.Scan(ScanOpts{After: after, Limit: 300, MaxTags: 1})
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, it := range r.Items {
			got = append(got, it.ID)
			if !hasStr(it.Issues, IssueNoTags) && !hasStr(it.Issues, IssueThinTags) {
				t.Fatalf("#%d 应该标出标签少：%v", it.ID, it.Issues)
			}
		}
		if r.Next == 0 {
			break
		}
		after = r.Next
	}
	if len(got) != len(thin) || pages != 4 {
		t.Fatalf("应扫出 %d 条（4 页），得到 %d 条 %d 页", len(thin), len(got), pages)
	}
	for i := range got {
		if got[i] != thin[i] {
			t.Fatalf("第 %d 条：%d != %d", i, got[i], thin[i])
		}
	}

	// 按毛病、写入者筛
	r, _ := st.Scan(ScanOpts{Issue: IssueShortBody, MaxTags: -1})
	if len(r.Items) != 1 || !hasStr(r.Items[0].Issues, IssueNoTopic) || !hasStr(r.Items[0].Issues, IssueNoSource) {
		t.Fatalf("正文太短：%+v", r.Items)
	}
	r, _ = st.Scan(ScanOpts{Caller: "bot2", MaxTags: -1})
	if len(r.Items) != 1 {
		t.Fatalf("按写入者：%d", len(r.Items))
	}
	if _, err := st.Scan(ScanOpts{Issue: "乱写"}); err == nil {
		t.Fatal("不认识的毛病应该报错")
	}

	// 体检汇总
	q, err := st.Quality()
	if err != nil {
		t.Fatal(err)
	}
	if q.Total != 2501 || q.Issues[IssueNoTags] != 500 || q.Issues[IssueThinTags] != 500 || q.ByCaller[0].Caller != "hermes" || q.ByCaller[0].ThinTags != 1000 {
		t.Fatalf("体检：%+v", q)
	}

	// 就地补标签：不产生新版本，检索按新标签能找到，留痕
	gen := st.Generation()
	res, err := st.Retag([]TagEdit{{ID: thin[1], Add: []string{"台积电", "芯片管制"}}, {ID: thin[0], Remove: []string{"InfoCollector"}, Add: []string{"出口管制"}},
		{ID: 999999, Add: []string{"x"}}, {ID: thin[1], Add: []string{"英伟达"}}}, "hermes")
	if err != nil {
		t.Fatal(err)
	}
	if !res[0].Changed || strings.Join(res[0].Tags, ",") != "英伟达,台积电,芯片管制" || res[2].Error == "" || res[3].Changed {
		t.Fatalf("retag：%+v", res)
	}
	if st.Generation() == gen {
		t.Fatal("改了标签应该让检索缓存失效")
	}
	sr, _ := st.Search(SearchOpts{Tag: "台积电", Limit: 10, NoCache: true})
	if len(sr.Hits) != 1 || sr.Hits[0].ID != thin[1] {
		t.Fatalf("按新标签检索：%+v", sr.Hits)
	}
	e, _ := st.Get(thin[1])
	if e.SupersededBy != nil || !strings.Contains(string(e.Meta), "tag_log") {
		t.Fatalf("应该就地改、留痕：%s", e.Meta)
	}
	e0, _ := st.Get(thin[0])
	if strings.Join(e0.Tags, ",") != "ic-event-0,出口管制" {
		t.Fatalf("去标签：%v", e0.Tags)
	}
	r, _ = st.Scan(ScanOpts{MaxTags: 1, Limit: 5})
	if r.Items[0].ID != thin[0] || r.Items[1].ID != thin[2] { // thin[0] 补完还是只有 1 个有意义的标签；thin[1] 补够了
		t.Fatal("补够标签的不该再出现在标签少里")
	}

	// 主题历史翻页
	list, next, _ := st.TopicHistory("测试/", 0, 1000)
	list2, next2, _ := st.TopicHistory("测试/", next, 5000)
	if len(list) != 1000 || next == 0 || len(list2) != 1500 || next2 != 0 || list2[0].ID != next+1 {
		t.Fatalf("主题历史翻页：%d %d %d %d", len(list), next, len(list2), next2)
	}
}
