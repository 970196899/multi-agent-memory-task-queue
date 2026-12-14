package store

import (
	"database/sql"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// 量级标签（facet）：写入时从正文里自动抽出来的「近似值」，不用谁去打。
//
// 人联想时常常不是因为两件事有同一个名字，而是因为「差不多」：三万多的显卡、十来万的车、差不多数额的年薪，
// 被价格连到一起；96G 显存的改装卡和 96G 的专业卡，被容量连到一起。
// 这里把正文里的数字按维度分档，同一档的记忆就有了一条看不见的连线：
//   价位   金额（换算成人民币）  首发价一万出头 / 涨到 3 万 / 年薪 20 万 / $1,999
//   容量   显存、内存、硬盘      96G 显存 / 512GB 统一内存 / 4TB SSD
//   参数   模型规模              35B-A3B / 2.74 万亿参数
//   涨跌   变化方向和幅度        涨 595% / 下跌 47% / 翻倍
// 它们和用户的标签分开存（entry_facets 表），不进标签列表、不进心头；只给漫游和以后按量级筛选用。
// 改了抽取规则就把 facetVersion 加一：下次启动会对全部记忆重算一遍。

const facetVersion = "1"

const facetSchema = `CREATE TABLE IF NOT EXISTS entry_facets(facet TEXT NOT NULL, eid INTEGER NOT NULL, PRIMARY KEY(facet, eid)) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS ix_entry_facets_eid ON entry_facets(eid);`

type bucket struct {
	max   float64 // 上界（不含）
	label string
}

// 档位按对数大致等分：相邻两档差 3 倍左右，所以「3 万的显卡」和「10 万的车」是相邻档、漫游时也能连上（权重低一些）。
var facetDims = map[string][]bucket{
	"价位": {{100, "百元以下"}, {1000, "百元级"}, {5000, "千元级"}, {10000, "五千到一万"}, {30000, "1万-3万"}, {100000, "3万-10万"},
		{300000, "10万-30万"}, {1e6, "30万-100万"}, {1e7, "百万级"}, {1e8, "千万级"}, {1e9, "亿级"}, {1e10, "十亿级"}, {1e11, "百亿级"},
		{1e12, "千亿级"}, {math.Inf(1), "万亿级"}},
	"容量": {{9, "8G及以下"}, {17, "12-16G"}, {33, "24-32G"}, {65, "48-64G"}, {129, "96-128G"}, {257, "192-256G"}, {513, "384-512G"},
		{2049, "1T-2T"}, {math.Inf(1), "4T以上"}},
	"参数": {{4, "4B以下"}, {11, "4-10B"}, {41, "10-40B"}, {101, "40-100B"}, {301, "100-300B"}, {1001, "300B-1T"}, {math.Inf(1), "1T以上"}},
}

// 涨跌不是一条数轴：大涨和大跌不相邻，是相反。
var trendOpposite = map[string]string{"涨跌:大涨": "涨跌:大跌", "涨跌:大跌": "涨跌:大涨", "涨跌:上涨": "涨跌:下跌", "涨跌:下跌": "涨跌:上涨"}

const usdCNY = 7.2

const numPat = `(\d+(?:,\d{3})*(?:\.\d+)?|[一二两三四五六七八九十]+)`

var (
	reCNYSign = regexp.MustCompile(`[¥￥]\s*` + numPat + `\s*(万亿|亿|万|千|[kKwW])?`)
	reCNYUnit = regexp.MustCompile(numPat + `\s*(万亿|亿|万|千|[kKwW])?\s*(?:多|余)?\s*(?:元|块钱|块|人民币|RMB)`)
	reUSDSign = regexp.MustCompile(`\$\s*` + numPat + `\s*(万亿|亿|万|千|[kKMB]|billion|million|bn)?`)
	reUSDUnit = regexp.MustCompile(numPat + `\s*(万亿|亿|万|千|[kKMB]|billion|million)?\s*(?:多|余)?\s*(?:美元|美金|刀)`)
	// 没写「元」的金额：前面 8 个字以内有价格类的词才算（「年薪 20 万」「首发价一万出头」），免得把「20 万播放」当钱
	reCNYBare = regexp.MustCompile(numPat + `\s*(万亿|亿|万|千|[wW])`)
	priceCtx  = regexp.MustCompile(`价|售|卖|买|花了|贵|薪|工资|收入|成本|预算|报价|租|月费|年费|定价|身价|值|涨到|跌到|降到|要|掏`)
	notMoney  = regexp.MustCompile(`^\s*(?:多|余)?\s*(?:人|次|条|台|张|播放|粉|字|行|个|名|部|辆|套|件|篇|token|颗|片|帧|小时|公里|平方|吨|股|户|家|倍|%)`)

	reCap    = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*(GB|TB|G|T)(?:[^A-Za-z0-9]|$)`)
	capCtx   = regexp.MustCompile(`(?i)显存|内存|存储|硬盘|SSD|容量|HBM|DDR|闪存|RAM|VRAM|统一内存|盘|魔改|改装`)
	reParamB = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*[Bb](?:[^A-Za-z0-9]|$)`)
	reParamZ = regexp.MustCompile(numPat + `\s*(万亿|亿)\s*(?:个)?\s*参数`)
	notParam = regexp.MustCompile(`^\s*(?:tokens?|美元|美金|USD|dollars?|次|条|用户|人)`)

	reUp     = regexp.MustCompile(`(?:暴涨|大涨|飙升|上涨|涨价|增长|增加|提升|提高|上升|上调|涨)[了约近超过达到幅为至逾]{0,4}\s*(\d+(?:\.\d+)?)\s*%`)
	reDown   = regexp.MustCompile(`(?:暴跌|大跌|下跌|下降|降价|回落|缩水|减少|下调|降低|跌|降)[了约近超过达到幅为至逾]{0,4}\s*(\d+(?:\.\d+)?)\s*%`)
	reDouble = regexp.MustCompile(`翻倍|翻番|翻了?\s*\d+\s*倍|涨了?\s*\d+\s*倍|涨到原来的\s*\d+\s*倍`)
)

var cnDigit = map[rune]float64{'一': 1, '二': 2, '两': 2, '三': 3, '四': 4, '五': 5, '六': 6, '七': 7, '八': 8, '九': 9}

// parseNum：阿拉伯数字（可带千分位、小数）或简单的中文数字（一、十五、二十三）。
func parseNum(s string) (float64, bool) {
	if s == "" {
		return 0, false
	}
	if s[0] >= '0' && s[0] <= '9' {
		v, err := strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64)
		return v, err == nil
	}
	var v, cur float64
	for _, r := range s {
		if r == '十' {
			if cur == 0 {
				cur = 1
			}
			v += cur * 10
			cur = 0
			continue
		}
		d, ok := cnDigit[r]
		if !ok {
			return 0, false
		}
		cur = d
	}
	return v + cur, true
}

func multOf(u string) float64 {
	switch u {
	case "万亿":
		return 1e12
	case "亿":
		return 1e8
	case "万", "w", "W":
		return 1e4
	case "千", "k", "K":
		return 1e3
	case "M", "million":
		return 1e6
	case "B", "billion", "bn":
		return 1e9
	}
	return 1
}

func bucketOf(dim string, v float64) string {
	if v <= 0 || math.IsNaN(v) {
		return ""
	}
	for _, b := range facetDims[dim] {
		if v < b.max {
			return dim + ":" + b.label
		}
	}
	return ""
}

// adjacentFacets：同一维度上相邻的档（价位、容量、参数）；涨跌没有相邻，只有相反。
func adjacentFacets(f string) []string {
	dim, label, ok := strings.Cut(f, ":")
	if !ok {
		return nil
	}
	bs := facetDims[dim]
	for i, b := range bs {
		if b.label != label {
			continue
		}
		var out []string
		if i > 0 {
			out = append(out, dim+":"+bs[i-1].label)
		}
		if i+1 < len(bs) {
			out = append(out, dim+":"+bs[i+1].label)
		}
		return out
	}
	return nil
}

// precedingRunes：s[:end] 最后 n 个字。
func precedingRunes(s string, end, n int) string {
	i := end
	for k := 0; k < n && i > 0; k++ {
		_, sz := utf8.DecodeLastRuneInString(s[:i])
		i -= sz
	}
	return s[i:end]
}

// ExtractFacets 从一段文字里抽量级标签（去重，最多 8 个）。
func ExtractFacets(text string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(f string) {
		if f != "" && !seen[f] && len(out) < 8 {
			seen[f] = true
			out = append(out, f)
		}
	}
	// 金额：先认有币种标记的，记下位置；没写「元」的只在没被占掉、且前文像在说价格时才算
	var taken [][2]int
	overlap := func(a, b int) bool {
		for _, t := range taken {
			if a < t[1] && b > t[0] {
				return true
			}
		}
		return false
	}
	money := func(re *regexp.Regexp, rate float64) {
		for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
			if overlap(m[0], m[1]) {
				continue
			}
			v, ok := parseNum(text[m[2]:m[3]])
			if !ok {
				continue
			}
			unit := ""
			if m[4] >= 0 {
				unit = text[m[4]:m[5]]
			}
			taken = append(taken, [2]int{m[0], m[1]})
			add(bucketOf("价位", v*multOf(unit)*rate))
		}
	}
	money(reCNYSign, 1)
	money(reUSDSign, usdCNY)
	money(reUSDUnit, usdCNY)
	money(reCNYUnit, 1)
	for _, m := range reCNYBare.FindAllStringSubmatchIndex(text, -1) {
		if overlap(m[0], m[1]) || notMoney.MatchString(text[m[1]:]) || !priceCtx.MatchString(precedingRunes(text, m[0], 8)) {
			continue
		}
		if v, ok := parseNum(text[m[2]:m[3]]); ok {
			add(bucketOf("价位", v*multOf(text[m[4]:m[5]])))
		}
	}
	// 容量：写了 GB/TB 的直接算；只写 G/T 的（96G）要前后有显存、内存、硬盘这类词，免得把 5G 网络当容量
	for _, m := range reCap.FindAllStringSubmatchIndex(text, -1) {
		v, _ := strconv.ParseFloat(text[m[2]:m[3]], 64)
		unit := text[m[4]:m[5]]
		if unit == "G" || unit == "T" {
			after := text[m[5]:]
			if len(after) > 30 {
				after = after[:30]
			}
			if !capCtx.MatchString(precedingRunes(text, m[0], 8) + after) {
				continue
			}
		}
		if unit == "T" || unit == "TB" {
			v *= 1024
		}
		add(bucketOf("容量", v))
	}
	// 参数量：35B（不算 A3B 这种激活参数、$5B 这种钱、1.8B tokens）；2.74 万亿参数
	for _, m := range reParamB.FindAllStringSubmatchIndex(text, -1) {
		if m[2] > 0 {
			prev := text[m[2]-1]
			if prev == 'A' || prev == 'a' || prev == '$' || prev == '.' {
				continue
			}
		}
		if notParam.MatchString(text[m[3]+1:]) {
			continue
		}
		v, _ := strconv.ParseFloat(text[m[2]:m[3]], 64)
		add(bucketOf("参数", v))
	}
	for _, m := range reParamZ.FindAllStringSubmatchIndex(text, -1) {
		if v, ok := parseNum(text[m[2]:m[3]]); ok {
			add(bucketOf("参数", v*multOf(text[m[4]:m[5]])/1e9))
		}
	}
	// 涨跌
	for _, m := range reUp.FindAllStringSubmatch(text, -1) {
		v, _ := strconv.ParseFloat(m[1], 64)
		if v >= 50 {
			add("涨跌:大涨")
		} else if v > 0 {
			add("涨跌:上涨")
		}
	}
	if reDouble.MatchString(text) {
		add("涨跌:大涨")
	}
	for _, m := range reDown.FindAllStringSubmatch(text, -1) {
		v, _ := strconv.ParseFloat(m[1], 64)
		if v >= 30 {
			add("涨跌:大跌")
		} else if v > 0 {
			add("涨跌:下跌")
		}
	}
	return out
}

func facetText(topic, body string) string { return topic + "\n" + body }

// backfillFacets：抽取规则变了（或老库第一次升级）就对全部记忆重算量级标签。
func (s *Store) backfillFacets() error {
	var v string
	s.db.QueryRow(`SELECT v FROM kv WHERE k='facets_version'`).Scan(&v)
	if v == facetVersion {
		return nil
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM entry_facets`); err != nil {
		return err
	}
	rows, err := tx.Query(`SELECT id, topic, body FROM entries`)
	if err != nil {
		return err
	}
	type row struct {
		id          int64
		topic, body string
	}
	var all []row
	for rows.Next() {
		var r row
		rows.Scan(&r.id, &r.topic, &r.body)
		all = append(all, r)
	}
	rows.Close()
	for _, r := range all {
		if err := indexFacets(tx, r.id, r.topic, r.body); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO kv(k,v) VALUES('facets_version',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, facetVersion); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.bump()
	return nil
}

func indexFacets(tx *sql.Tx, id int64, topic, body string) error {
	for _, f := range ExtractFacets(facetText(topic, body)) {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO entry_facets(facet,eid) VALUES(?,?)`, f, id); err != nil {
			return err
		}
	}
	return nil
}

// FacetsOf 一条记忆的量级标签。
func (s *Store) FacetsOf(id int64) []string {
	rows, err := s.db.Query(`SELECT facet FROM entry_facets WHERE eid=? ORDER BY facet`, id)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var f string
		rows.Scan(&f)
		out = append(out, f)
	}
	return out
}
