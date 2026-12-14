package store

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// 标签之间的关系。同义词组（aliases）解决「同一个东西的不同写法」；这里是「不同的东西，但会让人想到一起」：
//
//   similar  近似    RTX 5090 ~ RTX 4090、本地部署 ~ 私有化（双向；不传递，A~B、B~C 不会让 A~C，免得越连越大）
//   is_a     上下位  RTX 5090 是一种 显卡、显卡 是一种 硬件（A 是 B 的一种；从上位词能走到同属一类的兄弟）
//   part_of  组成    显存 是 显卡 的一部分、HBM 是 显存 的一部分
//   cause    因果    内存涨价 导致 显卡涨价（有方向：顺着走比逆着走权重高）
//   opposite 对立    涨价 ↔ 降价、开源 ↔ 闭源（双向）
//
// 关系挂在组名上：先按同义词组归一，所以给「降价」建的关系，「价格回落」也有。
// 关系由智能体或人手工加（tag_link 接口）；量级上的近似（价位、容量、参数、涨跌）不用加，写入时自动抽（facet.go）。

const tagLinkSchema = `
CREATE TABLE IF NOT EXISTS tag_links(a TEXT NOT NULL COLLATE NOCASE, b TEXT NOT NULL COLLATE NOCASE, rel TEXT NOT NULL,
  caller TEXT NOT NULL DEFAULT '', created_epoch INTEGER NOT NULL, PRIMARY KEY(a, b, rel)) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS ix_tag_links_b ON tag_links(b);`

var TagRels = map[string]string{"similar": "近似", "is_a": "上下位", "part_of": "组成", "cause": "因果", "opposite": "对立"}

var tagRelAlias = map[string]string{
	"近似": "similar", "相似": "similar", "同类": "similar", "像": "similar",
	"上下位": "is_a", "上位": "is_a", "属于": "is_a", "是一种": "is_a", "isa": "is_a",
	"组成": "part_of", "部分": "part_of", "部件": "part_of", "partof": "part_of",
	"因果": "cause", "导致": "cause", "造成": "cause", "causes": "cause",
	"对立": "opposite", "相反": "opposite", "反义": "opposite",
}

var symmetricRel = map[string]bool{"similar": true, "opposite": true}

// NormRel 关系名 → 内部名。
func NormRel(r string) (string, error) {
	k := strings.ToLower(strings.TrimSpace(r))
	if _, ok := TagRels[k]; ok {
		return k, nil
	}
	if v, ok := tagRelAlias[k]; ok {
		return v, nil
	}
	return "", fmt.Errorf("关系只能是 similar（近似）/ is_a（上下位）/ part_of（组成）/ cause（因果）/ opposite（对立）；同义写法用 aliases")
}

// TagEdge 从某个标签出发的一条边。Dir：+1 = 顺着关系（5090 → 显卡、涨价 → 后果），-1 = 逆着（显卡 → 5090）。
type TagEdge struct {
	To  string `json:"to"`
	Rel string `json:"rel"`
	Dir int    `json:"dir"`
}

// TagLink 一条关系（列表用）。
type TagLink struct {
	A       string `json:"a"`
	B       string `json:"b"`
	Rel     string `json:"rel"`
	Label   string `json:"label"`
	Phrase  string `json:"phrase"` // 一句话：「RTX 5090」是一种「显卡」
	Caller  string `json:"caller,omitempty"`
	Created string `json:"created_at"`
}

func relPhrase(a, b, rel string) string {
	q := func(x string) string { return "「" + x + "」" }
	switch rel {
	case "similar":
		return q(a) + "近似" + q(b)
	case "is_a":
		return q(a) + "是一种" + q(b)
	case "part_of":
		return q(a) + "是" + q(b) + "的一部分"
	case "cause":
		return q(a) + "导致" + q(b)
	case "opposite":
		return q(a) + "和" + q(b) + "对立"
	}
	return q(a) + " " + rel + " " + q(b)
}

// canon：标签 → 同义词组的组名（不在组里就是它自己）。
func (s *Store) canon(tag string) string {
	s.aliasMu.RLock()
	defer s.aliasMu.RUnlock()
	if c, ok := s.aliasOf[strings.ToLower(strings.TrimSpace(tag))]; ok {
		return c
	}
	return strings.TrimSpace(tag)
}

// members：一个标签所在同义组的全部写法（含它自己）。
func (s *Store) members(tag string) []string {
	c := s.canon(tag)
	s.aliasMu.RLock()
	g := s.aliasGroups[c]
	s.aliasMu.RUnlock()
	if len(g) == 0 {
		return []string{c}
	}
	return append([]string(nil), g...)
}

func (s *Store) loadTagLinks() error {
	rows, err := s.db.Query(`SELECT a, b, rel FROM tag_links`)
	if err != nil {
		return err
	}
	defer rows.Close()
	m := map[string][]TagEdge{}
	add := func(from, to, rel string, dir int) {
		k := strings.ToLower(from)
		for _, e := range m[k] {
			if strings.EqualFold(e.To, to) && e.Rel == rel && e.Dir == dir {
				return
			}
		}
		m[k] = append(m[k], TagEdge{To: to, Rel: rel, Dir: dir})
	}
	for rows.Next() {
		var a, b, rel string
		if rows.Scan(&a, &b, &rel) != nil {
			continue
		}
		ca, cb := s.canon(a), s.canon(b)
		if strings.EqualFold(ca, cb) {
			continue
		}
		add(ca, cb, rel, 1)
		add(cb, ca, rel, -1)
	}
	s.linkMu.Lock()
	s.links = m
	s.linkMu.Unlock()
	return rows.Err()
}

// edgesOf 一个标签（按组名）的所有关系边。
func (s *Store) edgesOf(tag string) []TagEdge {
	s.linkMu.RLock()
	defer s.linkMu.RUnlock()
	return s.links[strings.ToLower(s.canon(tag))]
}

// ChildrenOf：下位词（是它的一种的那些），按组名。
func (s *Store) ChildrenOf(tag string) []string {
	var out []string
	for _, e := range s.edgesOf(tag) {
		if e.Rel == "is_a" && e.Dir == -1 {
			out = append(out, e.To)
		}
	}
	return out
}

func validTagName(t string) error {
	if t == "" {
		return errors.New("标签不能为空")
	}
	if utf8.RuneCountInString(t) > 40 {
		return fmt.Errorf("标签太长：%s", t)
	}
	return nil
}

// AddTagLink 加一条关系。a、b 是标签（任何写法都行，内部按组名归一）。
func (s *Store) AddTagLink(a, b, rel, caller string) (*TagLink, error) {
	a, b = strings.TrimPrefix(strings.TrimSpace(a), "#"), strings.TrimPrefix(strings.TrimSpace(b), "#")
	if err := validTagName(a); err != nil {
		return nil, err
	}
	if err := validTagName(b); err != nil {
		return nil, err
	}
	rel, err := NormRel(rel)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(s.canon(a), s.canon(b)) {
		return nil, fmt.Errorf("%s 和 %s 已经在同一个同义词组里，不用再连", a, b)
	}
	if symmetricRel[rel] && strings.ToLower(a) > strings.ToLower(b) {
		a, b = b, a
	}
	if rel == "is_a" || rel == "part_of" { // 不许成环：B 已经（间接）是 A 的一种，就不能再说 A 是 B 的一种
		if s.reaches(b, a, rel) {
			return nil, fmt.Errorf("会成环：%s 已经（间接）%s %s", b, map[string]string{"is_a": "是一种", "part_of": "是一部分"}[rel], a)
		}
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	t := now()
	if _, err := s.db.Exec(`INSERT INTO tag_links(a,b,rel,caller,created_epoch) VALUES(?,?,?,?,?) ON CONFLICT(a,b,rel) DO NOTHING`,
		a, b, rel, caller, t.Unix()); err != nil {
		return nil, err
	}
	if err := s.loadTagLinks(); err != nil {
		return nil, err
	}
	s.bump()
	return &TagLink{A: a, B: b, Rel: rel, Label: TagRels[rel], Phrase: relPhrase(a, b, rel), Caller: caller, Created: fmtTime(t)}, nil
}

// reaches：从 from 顺着 rel 往上走，能不能走到 to。
func (s *Store) reaches(from, to, rel string) bool {
	target := strings.ToLower(s.canon(to))
	seen := map[string]bool{}
	stack := []string{from}
	for len(stack) > 0 && len(seen) < 500 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		k := strings.ToLower(s.canon(cur))
		if k == target {
			return true
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		for _, e := range s.edgesOf(cur) {
			if e.Rel == rel && e.Dir == 1 {
				stack = append(stack, e.To)
			}
		}
	}
	return false
}

// RemoveTagLink 删关系；rel 为空 = a、b 之间的所有关系。
func (s *Store) RemoveTagLink(a, b, rel string) (int, error) {
	a, b = strings.TrimPrefix(strings.TrimSpace(a), "#"), strings.TrimPrefix(strings.TrimSpace(b), "#")
	q := `DELETE FROM tag_links WHERE ((a=? AND b=?) OR (a=? AND b=?))`
	args := []any{a, b, b, a}
	if rel != "" {
		r, err := NormRel(rel)
		if err != nil {
			return 0, err
		}
		q += ` AND rel=?`
		args = append(args, r)
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	res, err := s.db.Exec(q, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if err := s.loadTagLinks(); err != nil {
		return int(n), err
	}
	s.bump()
	return int(n), nil
}

// TagLinks 列关系：tag 非空 = 和它（按同义组）有关的；否则全部（新的在前）。
func (s *Store) TagLinks(tag string, limit int) ([]TagLink, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	q := `SELECT a, b, rel, caller, created_epoch FROM tag_links`
	var args []any
	if tag != "" {
		ms := s.members(tag)
		ph := strings.TrimSuffix(strings.Repeat("?,", len(ms)), ",")
		q += ` WHERE a IN (` + ph + `) OR b IN (` + ph + `)`
		for i := 0; i < 2; i++ {
			for _, m := range ms {
				args = append(args, m)
			}
		}
	}
	q += ` ORDER BY created_epoch DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TagLink{}
	for rows.Next() {
		var l TagLink
		var ep int64
		rows.Scan(&l.A, &l.B, &l.Rel, &l.Caller, &ep)
		l.Label = TagRels[l.Rel]
		l.Phrase = relPhrase(l.A, l.B, l.Rel)
		l.Created = fmtTime(time.Unix(ep, 0))
		out = append(out, l)
	}
	return out, nil
}
