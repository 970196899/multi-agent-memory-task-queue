package store

import (
	"fmt"
	"math/rand"
	"os"
	"testing"
	"time"
)

// L5_PERF=1 go test -tags sqlite_fts5 -run WanderPerf ./internal/store -v
func TestWanderPerf(t *testing.T) {
	if os.Getenv("L5_PERF") == "" {
		t.Skip("设 L5_PERF=1 才跑")
	}
	s := newTest(t)
	rng := rand.New(rand.NewSource(1))
	n := 50000
	for i := 0; i < n; i++ {
		tags := []string{fmt.Sprintf("话题%d", rng.Intn(3000)), fmt.Sprintf("话题%d", rng.Intn(3000)), fmt.Sprintf("类%d", rng.Intn(40))}
		body := fmt.Sprintf("第 %d 条，售价 %d 元，显存 %dG，涨 %d%%", i, 500+rng.Intn(200000), 8<<rng.Intn(5), rng.Intn(80))
		if _, err := s.Add(AddInput{Topic: fmt.Sprintf("t%d", i), Body: body, Tags: tags}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 300; i++ {
		s.AddTagLink(fmt.Sprintf("话题%d", rng.Intn(3000)), fmt.Sprintf("话题%d", rng.Intn(3000)), []string{"similar", "cause", "opposite"}[rng.Intn(3)], "t")
	}
	var worst time.Duration
	for i := 0; i < 20; i++ {
		t0 := time.Now()
		r, err := s.Wander(WanderOpts{ID: int64(1 + rng.Intn(n)), Steps: 6, Paths: 3})
		if err != nil {
			t.Fatal(err)
		}
		d := time.Since(t0)
		if d > worst {
			worst = d
		}
		if i == 0 {
			t.Log(r.Paths[0].Line)
		}
	}
	t.Logf("%d 条记忆，漫游 6 步 × 3 条路线，最慢 %v", n, worst)
}
