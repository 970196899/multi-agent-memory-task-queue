package store

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestPerson(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(filepath.Join(dir, "l5.db"), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	add := func(topic, body string, tags ...string) int64 {
		r, err := st.Add(AddInput{Topic: topic, Body: body, Kind: "judgment", Tags: tags, Caller: "t"})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	if _, err := st.AddAliases([]string{"黄仁勋", "Jensen Huang", "老黄"}); err != nil {
		t.Fatal(err)
	}
	p1 := add("人物/黄仁勋", "黄仁勋：英伟达 CEO\n总评：压力下加码", "人物画像", "黄仁勋")
	add("人物/苏姿丰", "苏姿丰：AMD CEO\n总评：稳健", "人物画像", "苏姿丰")
	if _, err := st.Add(AddInput{Topic: "人物/黄仁勋/预判/上调指引", Body: "下季度上调指引", Kind: "judgment", Unverified: true,
		Tags: []string{"假设", "人物预判", "黄仁勋"}, Caller: "t"}); err != nil {
		t.Fatal(err)
	}
	add("英伟达财报", "Jensen Huang 表示需求强劲，AMD 的苏姿丰随后也上调预期", "英伟达")
	add("英伟达越南投资", "宣布在越南追加投资", "老黄")
	add("无关", "鲍威尔讲话", "美联储")

	for _, q := range []string{"黄仁勋", "Jensen Huang", "人物/老黄"} {
		c, err := st.Person(q, 10)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if c.Name != "黄仁勋" || c.Profile == nil || c.Profile.ID != p1 || len(c.Calls) != 1 || len(c.Mentions) != 2 {
			t.Fatalf("%s: name=%s calls=%d mentions=%d", q, c.Name, len(c.Calls), len(c.Mentions))
		}
		if len(c.Related) != 1 || c.Related[0].Name != "苏姿丰" {
			t.Fatalf("关系人：%+v", c.Related)
		}
		if strings.Join(c.Aliases, ",") == "" {
			t.Fatal("应该带别名")
		}
	}
	// 画像被取代：读到的是新的
	r, _ := st.Add(AddInput{Topic: "人物/黄仁勋", Body: "黄仁勋：新画像", Kind: "judgment", Tags: []string{"人物画像"}, Supersedes: []int64{p1}, Caller: "t"})
	c, _ := st.Person("老黄", 10)
	if c.Profile.ID != r.ID {
		t.Fatalf("应该读到新画像 #%d，得到 #%d", r.ID, c.Profile.ID)
	}
	ps, _ := st.Persons(10)
	if len(ps) != 2 || ps[0].Name != "黄仁勋" || ps[0].Open != 1 {
		t.Fatalf("列表：%+v", ps)
	}
	if _, err := st.Person("没这个人", 10); err != ErrNotFound {
		t.Fatalf("没有的人应该 ErrNotFound：%v", err)
	}
}
