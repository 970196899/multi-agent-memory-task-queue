package store

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScanPerf(t *testing.T) {
	if os.Getenv("L5_SCAN_PERF") == "" {
		t.Skip()
	}
	dir := t.TempDir()
	st, _ := Open(filepath.Join(dir, "l5.db"), dir)
	defer st.Close()
	tx, _ := st.db.Begin()
	for i := 1; i <= 200000; i++ {
		tags := "英伟达,芯片"
		if i%4 == 0 {
			tags = "InfoCollector"
		}
		tx.Exec(`INSERT INTO entries(id,kind,topic,body,tags,source,created_at,created_epoch,caller,volatility,verified,content_hash,use_count) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,0)`,
			i, "fact", fmt.Sprintf("主题%d", i), "这是一条正文足够长的记忆，用来测试体检功能的速度。", tags, "s", "2026-01-01 00:00:00", 1767225600+i, "hermes", "slow", 1, fmt.Sprint(i))
		for _, tg := range splitTags(tags) {
			tx.Exec(`INSERT INTO entry_tags(tag,eid) VALUES(?,?)`, tg, i)
		}
	}
	tx.Commit()
	t0 := time.Now()
	q, err := st.Quality()
	t.Logf("quality 20万：%v %v %v", time.Since(t0), err, q.Issues)
	t0 = time.Now()
	n, after := 0, int64(0)
	for {
		r, _ := st.Scan(ScanOpts{After: after, Limit: 1000, MaxTags: 0})
		n += len(r.Items)
		if r.Next == 0 {
			break
		}
		after = r.Next
	}
	t.Logf("scan 无标签全库：%d 条 %v", n, time.Since(t0))
	t0 = time.Now()
	sr, _ := st.Search(SearchOpts{Tag: "InfoCollector", Limit: 200, NoCache: true})
	t.Logf("只按标签列：%d 条 %v", len(sr.Hits), time.Since(t0))
}
