package store

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// 体检：全库按编号翻页扫一遍，找出写得薄的记忆（标签少、没主题、正文太短、没出处），再就地补标签。
// 检索（search）是按相关度挑前几条的，不适合「每一条都看一遍」；全量扫用 Scan，补标签用 Retag。

// 记忆的毛病（issues）。
const (
	IssueNoTags    = "无标签"  // 一个有意义的标签都没有（机器编号、InfoCollector 这类来源标签不算）
	IssueThinTags  = "标签少"  // 有意义的标签只有 1 个
	IssueNoTopic   = "无主题"  //
	IssueShortBody = "正文太短" // 不到 20 个字
	IssueNoSource  = "无出处"  // 事实类没写出处
	IssueStale     = "到期未核" //
)

var AllIssues = []string{IssueNoTags, IssueThinTags, IssueNoTopic, IssueShortBody, IssueNoSource, IssueStale}

// ScanOpts 翻页扫描的条件。After 是上一页返回的 next（从 0 开始）。
type ScanOpts struct {
	After       int64
	Limit       int    // 每页最多返回几条，默认 200，最多 1000
	History     bool   // 连已取代、已撤回的也扫
	Kind        string //
	Tag         string //
	Caller      string // 只看某个写入者写的
	TopicPrefix string //
	Since       int64  // 写入时间
	Until       int64  //
	MaxTags     int    // 有意义的标签 ≤ 这个数（-1 = 不限）
	Issue       string // 只要有这个毛病的；"any" = 有任何毛病的
	Full        bool   // 带正文全文（默认正文截到 300 字，省流量）
}

// ScanItem 一条记忆 + 它的毛病。
type ScanItem struct {
	*Entry
	Issues   []string `json:"issues,omitempty"`
	RealTags int      `json:"real_tags"` // 有意义的标签数
}

// ScanResult：Next 不为 0 就还有，下一页传 After=Next。
type ScanResult struct {
	Items   []ScanItem `json:"items"`
	Next    int64      `json:"next"`
	Scanned int        `json:"scanned"` // 这一页实际翻过多少条（有筛选时会比返回的多）
}

const scanChunk = 2000
const scanBudget = 50000 // 每次调用最多翻这么多条就返回（筛得很严时不至于一次扫全库卡住），Next 接着翻

func (s *Store) issues(e *Entry, now int64) ([]string, int) {
	var re int64
	if e.Active && e.RecheckEpoch != nil {
		re = *e.RecheckEpoch
	}
	return s.issuesOf(e.Tags, e.Topic, utf8.RuneCountInString(strings.TrimSpace(e.Body)), e.Kind, e.Source, re, now)
}

// issuesOf recheck = 0 表示不用核对（或已失效）。
func (s *Store) issuesOf(tags []string, topic string, bodyLen int, kind, source string, recheck, now int64) ([]string, int) {
	real := 0
	for _, t := range tags {
		if !s.sysTag(t) {
			real++
		}
	}
	var out []string
	switch {
	case real == 0:
		out = append(out, IssueNoTags)
	case real == 1:
		out = append(out, IssueThinTags)
	}
	if strings.TrimSpace(topic) == "" {
		out = append(out, IssueNoTopic)
	}
	if bodyLen < 20 {
		out = append(out, IssueShortBody)
	}
	if kind == "fact" && strings.TrimSpace(source) == "" {
		out = append(out, IssueNoSource)
	}
	if recheck > 0 && recheck < now {
		out = append(out, IssueStale)
	}
	return out, real
}

// Scan 按编号从小到大翻页扫描。
func (s *Store) Scan(o ScanOpts) (*ScanResult, error) {
	if o.Limit <= 0 {
		o.Limit = 200
	}
	if o.Limit > 1000 {
		o.Limit = 1000
	}
	if o.Kind != "" {
		k, err := NormKind(o.Kind)
		if err != nil {
			return nil, err
		}
		o.Kind = k
	}
	if o.Issue != "" && o.Issue != "any" {
		ok := false
		for _, x := range AllIssues {
			ok = ok || x == o.Issue
		}
		if !ok {
			return nil, fmt.Errorf("issue 只能是 any 或 %s", strings.Join(AllIssues, " / "))
		}
	}
	where := []string{"id > ?"}
	args := []any{0}
	if !o.History {
		where = append(where, "superseded_by IS NULL", "(valid_to IS NULL OR valid_to > ?)")
		args = append(args, time.Now().Unix())
	}
	if o.Kind != "" {
		where = append(where, "kind = ?")
		args = append(args, o.Kind)
	}
	if o.Caller != "" {
		where = append(where, "caller = ?")
		args = append(args, o.Caller)
	}
	if o.TopicPrefix != "" {
		where = append(where, "topic >= ? AND topic < ?")
		args = append(args, o.TopicPrefix, o.TopicPrefix+"\U0010ffff")
	}
	if o.Since > 0 {
		where = append(where, "created_epoch >= ?")
		args = append(args, o.Since)
	}
	if o.Until > 0 {
		where = append(where, "created_epoch < ?")
		args = append(args, o.Until)
	}
	if o.Tag != "" {
		where = append(where, "id IN (SELECT eid FROM entry_tags WHERE tag = ?)")
		args = append(args, strings.TrimPrefix(o.Tag, "#"))
	}
	q := `SELECT ` + entryCols + ` FROM entries WHERE ` + strings.Join(where, " AND ") + ` ORDER BY id LIMIT ?`
	args = append(args, scanChunk)

	res := &ScanResult{Items: []ScanItem{}}
	now := time.Now().Unix()
	cursor := o.After
	for res.Scanned < scanBudget {
		args[0] = cursor
		rows, err := s.db.Query(q, args...)
		if err != nil {
			return nil, err
		}
		var batch []*Entry
		for rows.Next() {
			if e, err := scanEntry(rows); err == nil {
				batch = append(batch, e)
			}
		}
		rows.Close()
		if len(batch) == 0 {
			res.Next = 0
			return res, nil
		}
		for _, e := range batch {
			cursor = e.ID
			res.Scanned++
			iss, real := s.issues(e, now)
			if o.MaxTags >= 0 && real > o.MaxTags {
				continue
			}
			if o.Issue == "any" && len(iss) == 0 {
				continue
			}
			if o.Issue != "" && o.Issue != "any" && !hasStr(iss, o.Issue) {
				continue
			}
			if !o.Full {
				if r := []rune(e.Body); len(r) > 300 {
					e.Body = string(r[:300]) + "…"
				}
			}
			res.Items = append(res.Items, ScanItem{Entry: e, Issues: iss, RealTags: real})
			if len(res.Items) >= o.Limit {
				res.Next = cursor
				return res, nil
			}
		}
		if len(batch) < scanChunk {
			res.Next = 0
			return res, nil
		}
	}
	res.Next = cursor // 翻够预算了，还没到底
	return res, nil
}

func hasStr(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// QualityReport 全库体检汇总。
type QualityReport struct {
	Total    int            `json:"total"`     // 有效记忆数
	Issues   map[string]int `json:"issues"`    // 每种毛病多少条
	Clean    int            `json:"clean"`     // 没毛病的
	ByCaller []CallerIssues `json:"by_caller"` // 按写入者：谁写的薄
	Ms       float64        `json:"ms"`
}

type CallerIssues struct {
	Caller   string `json:"caller"`
	Total    int    `json:"total"`
	ThinTags int    `json:"thin_tags"` // 无标签 + 标签少
	Short    int    `json:"short"`
}

// Quality 扫一遍全部有效记忆，数每种毛病有多少（20 万条大约 1 秒）。
func (s *Store) Quality() (*QualityReport, error) {
	t0 := time.Now()
	rep := &QualityReport{Issues: map[string]int{}}
	for _, x := range AllIssues {
		rep.Issues[x] = 0
	}
	byC := map[string]*CallerIssues{}
	now := time.Now().Unix()
	// 只取判断毛病要用的几列（不读正文全文），20 万条一两秒
	rows, err := s.db.Query(`SELECT COALESCE(tags,''), COALESCE(topic,''), length(trim(COALESCE(body,''))), kind, COALESCE(source,''), COALESCE(recheck_epoch,0), COALESCE(caller,'')
		FROM entries WHERE superseded_by IS NULL AND (valid_to IS NULL OR valid_to > ?)`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tagCache := map[string][]string{}
	for rows.Next() {
		var tags, topic, kind, source, caller string
		var blen int
		var recheck int64
		if err := rows.Scan(&tags, &topic, &blen, &kind, &source, &recheck, &caller); err != nil {
			continue
		}
		tl, ok := tagCache[tags]
		if !ok {
			tl = splitTags(tags)
			if len(tagCache) < 100000 {
				tagCache[tags] = tl
			}
		}
		iss, _ := s.issuesOf(tl, topic, blen, kind, source, recheck, now)
		rep.Total++
		if len(iss) == 0 {
			rep.Clean++
		}
		for _, x := range iss {
			rep.Issues[x]++
		}
		c := byC[caller]
		if c == nil {
			c = &CallerIssues{Caller: caller}
			byC[caller] = c
		}
		c.Total++
		if hasStr(iss, IssueNoTags) || hasStr(iss, IssueThinTags) {
			c.ThinTags++
		}
		if hasStr(iss, IssueShortBody) {
			c.Short++
		}
	}
	for _, c := range byC {
		rep.ByCaller = append(rep.ByCaller, *c)
	}
	sortCallers(rep.ByCaller)
	rep.Ms = float64(time.Since(t0).Microseconds()) / 1000
	return rep, nil
}

func sortCallers(cs []CallerIssues) {
	for i := 1; i < len(cs); i++ {
		for j := i; j > 0 && cs[j].ThinTags > cs[j-1].ThinTags; j-- {
			cs[j], cs[j-1] = cs[j-1], cs[j]
		}
	}
}

// TagEdit 给一条记忆加 / 去标签。
type TagEdit struct {
	ID     int64    `json:"id"`
	Add    []string `json:"add"`
	Remove []string `json:"remove"`
}

type RetagResult struct {
	ID      int64    `json:"id"`
	Tags    []string `json:"tags,omitempty"`
	Changed bool     `json:"changed"`
	Error   string   `json:"error,omitempty"`
}

// Retag 就地改标签：不产生新版本、不改内容指纹，只重建这一条的索引；改动记在 meta.tag_log 里（最多留 20 次）。
// 一次最多 500 条。
func (s *Store) Retag(edits []TagEdit, by string) ([]RetagResult, error) {
	if len(edits) == 0 {
		return nil, fmt.Errorf("没有要改的（edits 为空）")
	}
	if len(edits) > 500 {
		return nil, fmt.Errorf("一次最多改 500 条，这次 %d 条", len(edits))
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	out := make([]RetagResult, 0, len(edits))
	changed := false
	for _, ed := range edits {
		r := RetagResult{ID: ed.ID}
		var tagsStr string
		var meta []byte
		if err := s.db.QueryRow(`SELECT tags, COALESCE(meta,'') FROM entries WHERE id=?`, ed.ID).Scan(&tagsStr, &meta); err != nil {
			r.Error = "没有这条"
			out = append(out, r)
			continue
		}
		old := splitTags(tagsStr)
		rm := map[string]bool{}
		for _, t := range splitTags(strings.Join(ed.Remove, ",")) {
			rm[strings.ToLower(t)] = true
		}
		var tags []string
		for _, t := range old {
			if !rm[strings.ToLower(t)] {
				tags = append(tags, t)
			}
		}
		tags = splitTags(strings.Join(append(tags, ed.Add...), ","))
		if len(tags) > 30 {
			r.Error = "标签太多（超过 30 个）"
			out = append(out, r)
			continue
		}
		r.Tags = tags
		if strings.Join(tags, ",") == strings.Join(old, ",") {
			out = append(out, r)
			continue
		}
		if err := s.retag(ed.ID, tags); err != nil {
			r.Error = err.Error()
			out = append(out, r)
			continue
		}
		// 留痕
		m := map[string]any{}
		if len(meta) > 0 {
			json.Unmarshal(meta, &m)
		}
		if m == nil { // meta 是 "null" 或不是对象
			m = map[string]any{}
		}
		var log []any
		if l, ok := m["tag_log"].([]any); ok {
			log = l
		}
		log = append(log, map[string]any{"at": time.Now().Format("2006-01-02 15:04:05"), "by": by, "from": old, "to": tags})
		if len(log) > 20 {
			log = log[len(log)-20:]
		}
		m["tag_log"] = log
		if b, err := json.Marshal(m); err == nil {
			s.db.Exec(`UPDATE entries SET meta=? WHERE id=?`, string(b), ed.ID)
		}
		r.Changed = true
		changed = true
		var added []string
		for _, t := range tags {
			if !containsFold(old, t) {
				added = append(added, t)
			}
		}
		s.useTags(added, useWrite, time.Now()) // 新挂上的标签算写入一次（心头、新连接能看到）
		out = append(out, r)
	}
	if changed {
		s.bump()
	}
	return out, nil
}

func containsFold(xs []string, x string) bool {
	for _, y := range xs {
		if strings.EqualFold(y, x) {
			return true
		}
	}
	return false
}
