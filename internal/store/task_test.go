package store

import (
	"testing"
	"time"
)

func TestTaskLifecycle(t *testing.T) {
	s := newTest(t)
	r, err := s.AddTask(TaskInput{Title: "整理今天的抖音热点", Body: "给我 5 条", Assignee: "hermes", Tags: []string{"抖音"}}, "infocollector")
	if err != nil || r.ID == 0 || r.Status != TaskOpen {
		t.Fatalf("add: %+v %v", r, err)
	}
	if r.AssigneeSeen == nil || *r.AssigneeSeen {
		t.Fatalf("hermes 没出现过，assignee_seen 应为 false")
	}
	open, _ := s.AddTask(TaskInput{Title: "谁都能做的", Priority: 5}, "infocollector")
	// 别人领：只能领到谁都能做的
	got, _ := s.ClaimTasks(ClaimOpts{Worker: "baize", Limit: 5})
	if len(got) != 1 || got[0].ID != open.ID {
		t.Fatalf("baize 应只领到公开任务：%+v", got)
	}
	// hermes 领：点名给自己的
	got, _ = s.ClaimTasks(ClaimOpts{Worker: "hermes"})
	if len(got) != 1 || got[0].ID != r.ID || got[0].ClaimedBy != "hermes" || got[0].Attempts != 1 {
		t.Fatalf("hermes 应领到点名任务：%+v", got)
	}
	if _, err := s.CompleteTask(r.ID, "baize", "x"); err == nil {
		t.Fatal("别人不能交别人领的任务")
	}
	done, err := s.CompleteTask(r.ID, "hermes", "5 条在 #123")
	if err != nil || done.Status != TaskDone || done.Result == "" {
		t.Fatalf("done: %+v %v", done, err)
	}
	// 去重键
	a, _ := s.AddTask(TaskInput{Title: "每日巡检", Key: "watch-2026-12-08"}, "cron")
	b, _ := s.AddTask(TaskInput{Title: "每日巡检", Key: "watch-2026-12-08"}, "cron")
	if !b.Existed || a.ID != b.ID {
		t.Fatalf("去重键应返回原任务")
	}
	// 失败重试放回队列
	got, _ = s.ClaimTasks(ClaimOpts{Worker: "baize", Tag: ""})
	f, _ := s.FailTask(got[0].ID, "baize", "网络不通", true)
	if f.Status != TaskOpen || f.ClaimedBy != "" {
		t.Fatalf("retry 应放回队列：%+v", f)
	}
	// 撤销：只有发布方
	if _, err := s.CancelTask(a.ID, "baize", ""); err == nil {
		t.Fatal("非发布方不能撤销")
	}
	if c, err := s.CancelTask(a.ID, "cron", "不需要了"); err != nil || c.Status != TaskCancelled {
		t.Fatalf("cancel: %v", err)
	}
	// 到期撤下：把 open 的任务过期时间改到过去
	x, _ := s.AddTask(TaskInput{Title: "发给不存在的人", Assignee: "nobody"}, "infocollector")
	s.db.Exec(`UPDATE tasks SET expires_epoch=? WHERE id=?`, time.Now().Unix()-1, x.ID)
	e, _ := s.ExpireTasks()
	if e < 1 {
		t.Fatalf("应撤下到期任务")
	}
	g, _ := s.GetTask(x.ID)
	if g.Status != TaskExpired {
		t.Fatalf("应为 expired：%s", g.Status)
	}
	// 租约到期：回到队列，可被重新领取；尝试次数用完记失败
	y, _ := s.AddTask(TaskInput{Title: "会超时的", MaxAttempts: 2}, "infocollector")
	for i := 0; i < 2; i++ {
		got, _ = s.ClaimTasks(ClaimOpts{Worker: "w", Limit: 1, Tag: ""})
		var hit bool
		for _, t2 := range got {
			if t2.ID == y.ID {
				hit = true
			}
		}
		if !hit { // 别的公开任务先被领了，再领一次
			got, _ = s.ClaimTasks(ClaimOpts{Worker: "w", Limit: 5})
		}
		s.db.Exec(`UPDATE tasks SET lease_epoch=? WHERE id=?`, time.Now().Unix()-1, y.ID)
	}
	s.ExpireTasks()
	g, _ = s.GetTask(y.ID)
	if g.Status != TaskFailed {
		t.Fatalf("两次超时应记失败：%+v", g)
	}
	l, _ := s.ListTasks(TaskListOpts{Mine: "hermes"})
	if len(l.Tasks) != 1 || l.Counts["done"] != 1 {
		t.Fatalf("mine 列表：%+v", l)
	}
	l, _ = s.ListTasks(TaskListOpts{Limit: 2})
	if len(l.Tasks) != 2 || l.Next == 0 {
		t.Fatalf("翻页：%+v", l)
	}
	// 长轮询：没有任务时等到超时返回空
	t0 := time.Now()
	got, _ = s.ClaimTasks(ClaimOpts{Worker: "idle", OnlyMine: true, WaitSecond: 2})
	if len(got) != 0 || time.Since(t0) < 1500*time.Millisecond {
		t.Fatalf("wait 应该等满")
	}
}
