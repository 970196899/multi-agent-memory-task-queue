package store

import (
	"sort"
	"strings"
)

// 人物：约定主题「人物/<名字>」是这个人的画像（每次重写取代旧的），「人物/<名字>/…」是关于他的承诺、预判等，
// 打了他名字（或别名）标签的其他条目是他的言行和相关事件。名字的各种写法用同义词组（aliases）归到一起。

const personPrefix = "人物/"

// PersonRef 列表里的一个人。
type PersonRef struct {
	Name    string   `json:"name"`
	Aliases []string `json:"aliases,omitempty"`
	ID      int64    `json:"id"` // 画像条目
	Summary string   `json:"summary"`
	Updated string   `json:"updated"`
	Open    int      `json:"open"`            // 还没见分晓的承诺和预判
	Count   int      `json:"count,omitempty"` // 关系人：一起出现的次数
}

// PersonCard 一个人的全部：画像、承诺和预判、最近的言行、常一起出现的人。
type PersonCard struct {
	Name     string      `json:"name"`
	Aliases  []string    `json:"aliases"`
	Profile  *Entry      `json:"profile"`
	Calls    []*Entry    `json:"calls"`    // 人物/<名字>/… ：承诺、预判（含已见分晓的）
	Mentions []*Entry    `json:"mentions"` // 打了他名字标签、或正文提到他的条目
	Related  []PersonRef `json:"related"`
}

func (s *Store) profileOf(names []string) *Entry {
	for _, n := range names {
		e, err := scanEntry(s.db.QueryRow(`SELECT `+entryCols+` FROM entries WHERE topic=? COLLATE NOCASE
			AND superseded_by IS NULL AND valid_to IS NULL ORDER BY created_epoch DESC LIMIT 1`, personPrefix+n))
		if err == nil {
			return e
		}
	}
	return nil
}

func (s *Store) entriesWhere(q string, args ...any) []*Entry {
	rows, err := s.db.Query(`SELECT `+entryCols+` FROM entries WHERE `+q, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []*Entry
	for rows.Next() {
		if e, err := scanEntry(rows); err == nil {
			out = append(out, e)
		}
	}
	return out
}

func firstLine(body string) string {
	lines := strings.Split(strings.TrimSpace(body), "\n")
	for _, l := range lines {
		if strings.HasPrefix(l, "总评：") {
			return strings.TrimPrefix(l, "总评：")
		}
	}
	if len(lines) > 0 {
		return lines[0]
	}
	return ""
}

func (s *Store) openCalls(name string) int {
	var n int
	s.db.QueryRow(`SELECT count(*) FROM entries WHERE topic LIKE ? ESCAPE '\' AND superseded_by IS NULL AND valid_to IS NULL
		AND verified=0`, likePrefix(personPrefix+name+"/")).Scan(&n)
	return n
}

func likePrefix(p string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(p) + "%"
}

// Persons 有画像的人，最近更新的在前。
func (s *Store) Persons(limit int) ([]PersonRef, error) {
	if limit <= 0 {
		limit = 50
	}
	list := s.entriesWhere(`topic LIKE ? ESCAPE '\' AND topic NOT LIKE ? ESCAPE '\' AND superseded_by IS NULL AND valid_to IS NULL
		ORDER BY created_epoch DESC, id DESC LIMIT ?`, likePrefix(personPrefix), likePrefix(personPrefix)+"/%", limit)
	out := make([]PersonRef, 0, len(list))
	for _, e := range list {
		name := strings.TrimPrefix(e.Topic, personPrefix)
		out = append(out, PersonRef{Name: name, Aliases: s.Expand(name)[1:], ID: e.ID, Summary: clipRunes(firstLine(e.Body), 120),
			Updated: e.CreatedAt, Open: s.openCalls(name)})
	}
	return out, nil
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// Person 读一个人（名字或任何一个别名都行）。没有画像也返回他的相关条目；什么都没有返回 ErrNotFound。
func (s *Store) Person(name string, limit int) (*PersonCard, error) {
	name = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), personPrefix))
	if name == "" {
		return nil, ErrNotFound
	}
	if limit <= 0 {
		limit = 12
	}
	names := s.Expand(name)
	c := &PersonCard{Name: name}
	if p := s.profileOf(names); p != nil {
		c.Profile = p
		c.Name = strings.TrimPrefix(p.Topic, personPrefix)
		names = s.Expand(c.Name)
	}
	c.Aliases = []string{}
	for _, n := range names {
		if !strings.EqualFold(n, c.Name) {
			c.Aliases = append(c.Aliases, n)
		}
	}
	c.Calls = s.entriesWhere(`topic LIKE ? ESCAPE '\' AND valid_to IS NULL AND superseded_by IS NULL ORDER BY created_epoch DESC LIMIT 30`,
		likePrefix(personPrefix+c.Name+"/"))

	// 言行：先看打了他名字标签的，再用全文检索补（事件事实常常只打了公司标签，正文里才有人名）
	seen := map[int64]bool{}
	if c.Profile != nil {
		seen[c.Profile.ID] = true
	}
	for _, e := range c.Calls {
		seen[e.ID] = true
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(names)), ",")
	args := make([]any, 0, len(names)+2)
	for _, n := range names {
		args = append(args, n)
	}
	args = append(args, likePrefix(personPrefix), limit)
	for _, e := range s.entriesWhere(`id IN (SELECT eid FROM entry_tags WHERE tag IN (`+ph+`)) AND topic NOT LIKE ? ESCAPE '\'
		AND superseded_by IS NULL AND valid_to IS NULL ORDER BY created_epoch DESC LIMIT ?`, args...) {
		if !seen[e.ID] {
			seen[e.ID] = true
			c.Mentions = append(c.Mentions, e)
		}
	}
	if len(c.Mentions) < limit {
		if r, err := s.Search(SearchOpts{Q: c.Name, Limit: limit * 2, NoCache: true}); err == nil {
			for _, h := range r.Hits {
				if seen[h.ID] || strings.HasPrefix(h.Topic, personPrefix) || len(c.Mentions) >= limit {
					continue
				}
				if !mentions(h.Entry, names) {
					continue
				}
				seen[h.ID] = true
				c.Mentions = append(c.Mentions, h.Entry)
			}
		}
	}
	sort.SliceStable(c.Mentions, func(i, j int) bool { return c.Mentions[i].CreatedEpoch > c.Mentions[j].CreatedEpoch })

	if c.Profile == nil && len(c.Calls) == 0 && len(c.Mentions) == 0 {
		return nil, ErrNotFound
	}
	c.Related = s.relatedPersons(c.Name, c.Mentions)
	return c, nil
}

func mentions(e *Entry, names []string) bool {
	text := strings.ToLower(e.Topic + " " + e.Body + " " + strings.Join(e.Tags, " "))
	for _, n := range names {
		if len([]rune(n)) >= 2 && strings.Contains(text, strings.ToLower(n)) {
			return true
		}
	}
	return false
}

// relatedPersons 和他一起出现在言行条目里的其他有画像的人。
func (s *Store) relatedPersons(self string, ms []*Entry) []PersonRef {
	people, _ := s.Persons(500)
	count := map[string]int{}
	for _, p := range people {
		if strings.EqualFold(p.Name, self) {
			continue
		}
		names := append([]string{p.Name}, p.Aliases...)
		for _, e := range ms {
			if mentions(e, names) {
				count[p.Name]++
			}
		}
	}
	var out []PersonRef
	for _, p := range people {
		if n := count[p.Name]; n > 0 {
			p.Count = n
			out = append(out, p)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Count > out[j].Count })
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}
