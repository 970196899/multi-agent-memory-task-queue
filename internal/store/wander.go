package store

import (
	"errors"
	"math"
	"math/rand"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// 漫游：思绪翻飞式的发散联想。
//
// 和 Relate（联想）的区别：联想是收敛的，找和起点共享标签最多的记忆，越找越像；
// 漫游是发散的，像人走神：「5090 降价」→ 想到 5090 首发一万多、现在三万多 → 想到 5090 能改 96G → 96G 显存想到 RTX Pro 6000
// → 它的价格够买辆小汽车 → 车的价格和自己的年薪差不多 → 工作还没着落……每一步只要和上一条有一点关系就走，走远了也不回头。
//
// 图：节点是记忆，边是「连接点」——
//   同标签     两条记忆打了同一个标签（按同义词组归一：降价 = 价格回落）
//   标签关系   近似、上位、下位、同属一类、组成、因果、对立（tag_links）
//   量级       同一价位 / 容量 / 参数档，或相邻一档；涨跌方向相反（entry_facets，写入时自动抽）
// 每一步：看当前记忆的所有连接点，按「稀有度 × 边的权重 × 新鲜度」给下一条候选打分，在前几名里带一点随机挑一条走过去。
// 规则：
//   - 同一条路线上，同一个连接点最多走两次，第二次打折——逼着思路换方向；
//   - 太泛的枢纽标签（AI、价格这种挂了很多记忆的）不走，走了等于没想；
//   - 已经走过的记忆不再去；几条路线之间也尽量不重复，各走各的方向。
// 返回完整路线：每一步是哪条记忆、经由哪个连接点、什么关系，智能体可以把这条思路讲出来，也能判断哪一步扯远了。

type WanderOpts struct {
	Q       string  `json:"q"`      // 从检索结果出发
	ID      int64   `json:"id"`     // 或从指定的一条出发
	Steps   int     `json:"steps"`  // 每条路线最多走几步（默认 6，最多 10）
	Paths   int     `json:"paths"`  // 几条路线（默认 3，最多 6）
	Seed    int64   `json:"seed"`   // 随机种子；0 = 每次不一样
	Temp    float64 `json:"temp"`   // 随机程度：默认 0.7，越大越跳（1.5 已经很飘）
	Greedy  bool    `json:"greedy"` // 不要随机：每步都走分最高的（同样的库、同样的起点，结果每次一样）
	Caller  string  `json:"caller"`
	Explain bool    `json:"explain"` // 每一步带上候选数
}

type WanderVia struct {
	Rel   string `json:"rel"`   // same / synonym / similar / broader / narrower / sibling / part / whole / cause / effect / opposite / facet / facet_near / facet_opposite
	Label string `json:"label"` // 给人看的一句话：同标签「RTX 5090」/「RTX 5090」和「RTX 4090」同属「显卡」/ 同在「价位:3万-10万」
	From  string `json:"from"`  // 当前记忆上的连接点
	To    string `json:"to"`    // 下一条记忆上的连接点
}

type WanderStep struct {
	ID         int64      `json:"id"`
	Kind       string     `json:"kind"`
	Topic      string     `json:"topic"`
	Snippet    string     `json:"snippet"`
	CreatedAt  string     `json:"created_at"`
	Caller     string     `json:"caller,omitempty"`
	Via        *WanderVia `json:"via,omitempty"` // 第一步（起点）没有
	Score      float64    `json:"score,omitempty"`
	Candidates int        `json:"candidates,omitempty"`
}

type WanderPath struct {
	Steps []WanderStep `json:"steps"`
	Line  string       `json:"line"` // 一行概括：A →(同标签 5090)→ B →(价位相近)→ C
}

type WanderResult struct {
	Paths   []WanderPath `json:"paths"`
	Skipped []string     `json:"skipped_hubs,omitempty"` // 因为太泛没走的连接点
	Ms      float64      `json:"ms"`
}

// 边的权重：同标签最直接；量级上的近似和逆着因果走最弱。
var wanderW = map[string]float64{
	"same": 1.0, "similar": 0.75, "narrower": 0.6, "effect": 0.65, "broader": 0.55, "opposite": 0.55, "sibling": 0.5,
	"part": 0.5, "whole": 0.5, "cause": 0.45, "facet": 0.6, "facet_near": 0.3, "facet_opposite": 0.4,
}

// 连接点：tag 用组名，facet 用「维度:档」。
type handle struct {
	key   string // 小写，去重用：t:组名 / f:价位:1万-3万
	name  string
	facet bool
}

type hop struct {
	to    handle
	rel   string
	label string
}

func (s *Store) handlesOf(id int64) []handle {
	var out []handle
	seen := map[string]bool{}
	for _, t := range s.tagsOfEntry(id) {
		if s.mind != nil && s.sysTag(t) {
			continue
		}
		c := s.canon(t)
		k := "t:" + strings.ToLower(c)
		if !seen[k] {
			seen[k] = true
			out = append(out, handle{key: k, name: c})
		}
	}
	for _, f := range s.FacetsOf(id) {
		k := "f:" + f
		if !seen[k] {
			seen[k] = true
			out = append(out, handle{key: k, name: f, facet: true})
		}
	}
	return out
}

func (s *Store) tagsOfEntry(id int64) []string {
	rows, err := s.db.Query(`SELECT tag FROM entry_tags WHERE eid=?`, id)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		rows.Scan(&t)
		out = append(out, t)
	}
	return out
}

// hopsFrom：从一个连接点能走到哪些连接点。label 是给人看的一句话：「RTX 5090」是一种「显卡」。
func (s *Store) hopsFrom(h handle) []hop {
	q := func(x string) string { return "「" + x + "」" }
	tag := func(name, rel, label string) hop {
		c := s.canon(name)
		return hop{to: handle{key: "t:" + strings.ToLower(c), name: c}, rel: rel, label: label}
	}
	fac := func(f, rel, label string) hop {
		return hop{to: handle{key: "f:" + f, name: f, facet: true}, rel: rel, label: label}
	}
	a := h.name
	if h.facet {
		out := []hop{fac(a, "facet", "同在"+q(a))}
		for _, n := range adjacentFacets(a) {
			out = append(out, fac(n, "facet_near", q(a)+"和"+q(n)+"相近"))
		}
		if o, ok := trendOpposite[a]; ok {
			out = append(out, fac(o, "facet_opposite", q(a)+"对"+q(o)))
		}
		return out
	}
	out := []hop{{to: h, rel: "same", label: "同标签" + q(a)}}
	for _, e := range s.edgesOf(a) {
		b := e.To
		switch {
		case e.Rel == "similar":
			out = append(out, tag(b, "similar", q(a)+"近似"+q(b)))
		case e.Rel == "opposite":
			out = append(out, tag(b, "opposite", q(a)+"和"+q(b)+"对立"))
		case e.Rel == "is_a" && e.Dir == 1: // a 是 b 的一种 → 上位；再从上位找兄弟
			out = append(out, tag(b, "broader", q(a)+"是一种"+q(b)))
			for _, sib := range s.edgesOf(b) {
				if sib.Rel == "is_a" && sib.Dir == -1 && !strings.EqualFold(sib.To, a) {
					out = append(out, tag(sib.To, "sibling", q(a)+"和"+q(sib.To)+"同属"+q(b)))
				}
			}
		case e.Rel == "is_a":
			out = append(out, tag(b, "narrower", q(b)+"是一种"+q(a)))
		case e.Rel == "part_of" && e.Dir == 1:
			out = append(out, tag(b, "whole", q(a)+"是"+q(b)+"的一部分"))
		case e.Rel == "part_of":
			out = append(out, tag(b, "part", q(b)+"是"+q(a)+"的一部分"))
		case e.Rel == "cause" && e.Dir == 1:
			out = append(out, tag(b, "effect", q(a)+"导致"+q(b)))
		case e.Rel == "cause":
			out = append(out, tag(b, "cause", q(b)+"导致"+q(a)))
		}
	}
	return out
}

type wanderCache struct {
	df    map[string]int
	ids   map[string][]int64
	total float64
	hub   int
}

// entriesOf：挂着这个连接点的有效记忆（新的在前，最多 60 条）和它的文档数。
func (s *Store) entriesOf(h handle, c *wanderCache) ([]int64, int) {
	if v, ok := c.ids[h.key]; ok {
		return v, c.df[h.key]
	}
	var ids []int64
	var df int
	nowS := time.Now().Unix()
	if h.facet {
		s.db.QueryRow(`SELECT count(*) FROM entry_facets WHERE facet=?`, h.name).Scan(&df)
		if df <= c.hub {
			ids = s.ids(`SELECT f.eid FROM entry_facets f JOIN entries e ON e.id=f.eid WHERE f.facet=? AND e.superseded_by IS NULL
				AND (e.valid_to IS NULL OR e.valid_to > ?) ORDER BY e.created_epoch DESC LIMIT 60`, h.name, nowS)
		}
	} else {
		ms := s.members(h.name)
		ph := strings.TrimSuffix(strings.Repeat("?,", len(ms)), ",")
		args := make([]any, 0, len(ms)+1)
		for _, m := range ms {
			args = append(args, m)
		}
		s.db.QueryRow(`SELECT count(DISTINCT eid) FROM entry_tags WHERE tag IN (`+ph+`)`, args...).Scan(&df)
		if df <= c.hub {
			ids = s.ids(`SELECT DISTINCT t.eid FROM entry_tags t JOIN entries e ON e.id=t.eid WHERE t.tag IN (`+ph+`) AND e.superseded_by IS NULL
				AND (e.valid_to IS NULL OR e.valid_to > ?) ORDER BY e.created_epoch DESC LIMIT 60`, append(args, nowS)...)
		}
	}
	c.ids[h.key], c.df[h.key] = ids, df
	return ids, df
}

func snippet(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}

func (s *Store) Wander(o WanderOpts) (*WanderResult, error) {
	t0 := time.Now()
	if o.Steps <= 0 {
		o.Steps = 6
	}
	if o.Steps > 10 {
		o.Steps = 10
	}
	if o.Paths <= 0 {
		o.Paths = 3
	}
	if o.Paths > 6 {
		o.Paths = 6
	}
	if o.Temp <= 0 {
		o.Temp = 0.7
	}
	if o.Temp > 3 {
		o.Temp = 3
	}
	if o.Greedy {
		o.Temp = 0
	}
	seed := o.Seed
	if seed == 0 {
		seed = time.Now().UnixNano()
	}
	rng := rand.New(rand.NewSource(seed))

	var starts []int64
	switch {
	case o.ID > 0:
		e, err := s.Get(o.ID)
		if err != nil {
			return nil, err
		}
		starts = []int64{e.ID}
	case strings.TrimSpace(o.Q) != "":
		r, err := s.Search(SearchOpts{Q: o.Q, Limit: o.Paths, Caller: o.Caller})
		if err != nil {
			return nil, err
		}
		for _, h := range r.Hits {
			starts = append(starts, h.ID)
		}
	default:
		return nil, errors.New("要给起点：q（从检索结果出发）或 id（从某条记忆出发）")
	}
	res := &WanderResult{Paths: []WanderPath{}}
	if len(starts) == 0 {
		return res, nil
	}
	c := &wanderCache{df: map[string]int{}, ids: map[string][]int64{}}
	var n int
	s.db.QueryRow(`SELECT count(*) FROM entries WHERE superseded_by IS NULL`).Scan(&n)
	c.total = float64(n)
	c.hub = int(hubShare * float64(n))
	if c.hub < 30 {
		c.hub = 30
	}
	skipped := map[string]bool{}
	visitedAll := map[int64]bool{}
	for _, id := range starts {
		visitedAll[id] = true
	}
	nowT := time.Now()
	for p := 0; p < o.Paths; p++ {
		start := starts[p%len(starts)]
		e, err := s.Get(start)
		if err != nil {
			continue
		}
		path := WanderPath{Steps: []WanderStep{stepOf(e, nil, 0, 0)}}
		used := map[string]int{} // 连接点 → 本路线走过几次
		visited := map[int64]bool{start: true}
		cur := start
		for step := 0; step < o.Steps; step++ {
			type cand struct {
				id    int64
				score float64
				via   WanderVia
				ways  int
			}
			best := map[int64]*cand{}
			for _, h := range s.handlesOf(cur) {
				if used[h.key] >= 2 {
					continue
				}
				for _, hp := range s.hopsFrom(h) {
					if used[hp.to.key] >= 2 {
						continue
					}
					ids, df := s.entriesOf(hp.to, c)
					if df > c.hub {
						skipped[hp.to.name] = true
						continue
					}
					if df == 0 {
						continue
					}
					rare := math.Log(math.Max(c.total, 2)/float64(df)) / math.Log(math.Max(c.total, 3))
					w := wanderW[hp.rel] * (0.3 + 0.7*rare)
					if used[h.key] > 0 || used[hp.to.key] > 0 {
						w *= 0.4
					}
					for _, id := range ids {
						if id == cur || visited[id] {
							continue
						}
						m := s.meta(id)
						if m == nil {
							continue
						}
						days := nowT.Sub(time.Unix(m.created, 0)).Hours() / 24
						sc := w * (0.7 + 0.3*math.Pow(0.5, days/90))
						if visitedAll[id] {
							sc *= 0.5 // 别的路线去过：让几条路线各走各的方向
						}
						x := best[id]
						if x == nil {
							x = &cand{id: id}
							best[id] = x
						}
						x.ways++
						if sc > x.score {
							x.score = sc
							x.via = WanderVia{Rel: hp.rel, Label: hp.label, From: h.name, To: hp.to.name}
						}
					}
				}
			}
			if len(best) == 0 {
				break
			}
			list := make([]*cand, 0, len(best))
			for _, x := range best {
				x.score *= 1 + 0.1*math.Min(float64(x.ways-1), 3) // 好几条路都通到它：更像真的有关系
				list = append(list, x)
			}
			sort.Slice(list, func(i, j int) bool {
				if list[i].score != list[j].score {
					return list[i].score > list[j].score
				}
				return list[i].id > list[j].id
			})
			pick := list[0]
			if o.Temp > 0 {
				k := len(list)
				if k > 8 {
					k = 8
				}
				var sum float64
				ws := make([]float64, k)
				for i := 0; i < k; i++ {
					ws[i] = math.Pow(list[i].score/list[0].score, 1/o.Temp)
					sum += ws[i]
				}
				r := rng.Float64() * sum
				for i := 0; i < k; i++ {
					if r -= ws[i]; r <= 0 {
						pick = list[i]
						break
					}
				}
			}
			ne, err := s.Get(pick.id)
			if err != nil {
				break
			}
			via := pick.via
			cnt := 0
			if o.Explain {
				cnt = len(list)
			}
			path.Steps = append(path.Steps, stepOf(ne, &via, round3(pick.score), cnt))
			used["t:"+strings.ToLower(via.From)]++
			used["f:"+via.From]++
			if via.To != via.From {
				used["t:"+strings.ToLower(via.To)]++
				used["f:"+via.To]++
			}
			visited[pick.id], visitedAll[pick.id] = true, true
			cur = pick.id
		}
		path.Line = pathLine(path.Steps)
		res.Paths = append(res.Paths, path)
	}
	for k := range skipped {
		res.Skipped = append(res.Skipped, k)
	}
	sort.Strings(res.Skipped)
	res.Ms = round3(float64(time.Since(t0).Microseconds()) / 1000)
	return res, nil
}

func (s *Store) meta(id int64) *candMeta {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return s.metas[id]
}

func stepOf(e *Entry, via *WanderVia, score float64, cands int) WanderStep {
	return WanderStep{ID: e.ID, Kind: e.Kind, Topic: e.Topic, Snippet: snippet(e.Body, 80), CreatedAt: e.CreatedAt, Caller: e.Caller,
		Via: via, Score: score, Candidates: cands}
}

func pathLine(steps []WanderStep) string {
	var b strings.Builder
	for i, st := range steps {
		if i > 0 {
			b.WriteString(" →（" + st.Via.Label + "）→ ")
		}
		name := st.Topic
		if name == "" {
			name = st.Snippet
		}
		b.WriteString("#" + strconv.FormatInt(st.ID, 10) + " " + snippet(name, 24))
	}
	return b.String()
}
