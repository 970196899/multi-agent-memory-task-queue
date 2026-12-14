package store

// 任务：智能体之间派活。一方发布，另一方领取、做完回报结果——像消息队列，但可以指定由谁来接。
//
// 生命周期：
//   open（待领取）→ claimed（已领取，有租约）→ done（完成）/ failed（失败）
//   租约到期还没回报：自动回到 open，别人（或同一个接收方）可以再领；超过最多尝试次数就记 failed
//   发布方可以撤销（cancelled）；没人领的任务到期（默认 30 天）自动撤下（expired）
//
// 指定接收方：assignee 填接收方的名字（它调用时的 X-L5-Caller）；空 = 谁都可以领。
// 领任务时先给点名给自己的，再给谁都能领的；同等时优先级高的、早发布的先给。

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const taskSchema = `
CREATE TABLE IF NOT EXISTS tasks(
  id INTEGER PRIMARY KEY,
  title TEXT NOT NULL,
  body TEXT NOT NULL DEFAULT '',
  payload TEXT,
  tags TEXT NOT NULL DEFAULT '',
  creator TEXT NOT NULL DEFAULT '',
  assignee TEXT NOT NULL DEFAULT '',
  dedupe_key TEXT NOT NULL DEFAULT '',
  priority INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL DEFAULT 'open',
  claimed_by TEXT NOT NULL DEFAULT '',
  claimed_epoch INTEGER NOT NULL DEFAULT 0,
  lease_epoch INTEGER NOT NULL DEFAULT 0,
  attempts INTEGER NOT NULL DEFAULT 0,
  max_attempts INTEGER NOT NULL DEFAULT 3,
  result TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  created_epoch INTEGER NOT NULL,
  updated_epoch INTEGER NOT NULL,
  expires_epoch INTEGER NOT NULL,
  done_epoch INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS ix_tasks_queue ON tasks(status, assignee, priority DESC, id);
CREATE INDEX IF NOT EXISTS ix_tasks_creator ON tasks(creator, id);
CREATE INDEX IF NOT EXISTS ix_tasks_claimed ON tasks(claimed_by, id);
CREATE INDEX IF NOT EXISTS ix_tasks_key ON tasks(creator, dedupe_key);
`

const (
	TaskOpen      = "open"
	TaskClaimed   = "claimed"
	TaskDone      = "done"
	TaskFailed    = "failed"
	TaskCancelled = "cancelled"
	TaskExpired   = "expired"

	TaskDefaultTTLDays = 30
	TaskDefaultLease   = 600 // 秒
)

var ErrTaskNotFound = errors.New("没有这个任务")

type Task struct {
	ID          int64           `json:"id"`
	Title       string          `json:"title"`
	Body        string          `json:"body"`
	Payload     json.RawMessage `json:"payload,omitempty"`
	Tags        []string        `json:"tags"`
	Creator     string          `json:"creator"`
	Assignee    string          `json:"assignee"` // 空 = 谁都可以领
	Key         string          `json:"key,omitempty"`
	Priority    int             `json:"priority"`
	Status      string          `json:"status"`
	ClaimedBy   string          `json:"claimed_by,omitempty"`
	ClaimedAt   string          `json:"claimed_at,omitempty"`
	LeaseUntil  string          `json:"lease_until,omitempty"`
	Attempts    int             `json:"attempts"`
	MaxAttempts int             `json:"max_attempts"`
	Result      string          `json:"result,omitempty"`
	Error       string          `json:"error,omitempty"`
	CreatedAt   string          `json:"created_at"`
	UpdatedAt   string          `json:"updated_at"`
	ExpiresAt   string          `json:"expires_at"`
	DoneAt      string          `json:"done_at,omitempty"`
}

type TaskInput struct {
	Title       string          `json:"title"`
	Body        string          `json:"body"`
	Payload     json.RawMessage `json:"payload"`
	Tags        []string        `json:"tags"`
	Assignee    string          `json:"assignee"`
	Key         string          `json:"key"`      // 去重键：同一发布方、同一个键，还没结束的任务只保留一个
	Priority    int             `json:"priority"` // 越大越先
	TTLDays     int             `json:"ttl_days"` // 多少天没人领就撤下，默认 30，最多 365
	MaxAttempts int             `json:"max_attempts"`
}

type TaskAddResult struct {
	*Task
	Existed bool `json:"existed,omitempty"`
	// AssigneeSeen：指定的接收方以前在 L5 出现过（写过记忆或领过任务）。false 时多半是名字写错了，
	// 或者那个智能体还没接入——任务不会报错，到期没人领就自动撤下。
	AssigneeSeen *bool `json:"assignee_seen,omitempty"`
}

func (s *Store) migrateTasks() error {
	_, err := s.db.Exec(taskSchema)
	return err
}

const taskCols = `id,title,body,COALESCE(payload,''),tags,creator,assignee,dedupe_key,priority,status,claimed_by,claimed_epoch,
lease_epoch,attempts,max_attempts,result,error,created_epoch,updated_epoch,expires_epoch,done_epoch`

func scanTask(sc interface{ Scan(...any) error }) (*Task, error) {
	t := &Task{}
	var payload, tags string
	var claimed, lease, created, updated, expires, done int64
	if err := sc.Scan(&t.ID, &t.Title, &t.Body, &payload, &tags, &t.Creator, &t.Assignee, &t.Key, &t.Priority, &t.Status,
		&t.ClaimedBy, &claimed, &lease, &t.Attempts, &t.MaxAttempts, &t.Result, &t.Error, &created, &updated, &expires, &done); err != nil {
		return nil, err
	}
	if payload != "" {
		t.Payload = json.RawMessage(payload)
	}
	if t.Tags = splitTags(tags); t.Tags == nil {
		t.Tags = []string{}
	}
	at := func(e int64) string {
		if e == 0 {
			return ""
		}
		return fmtTime(time.Unix(e, 0))
	}
	t.ClaimedAt, t.CreatedAt, t.UpdatedAt, t.ExpiresAt, t.DoneAt = at(claimed), at(created), at(updated), at(expires), at(done)
	if t.Status == TaskClaimed {
		t.LeaseUntil = at(lease)
	}
	return t, nil
}

func joinTags(tags []string) string {
	var out []string
	seen := map[string]bool{}
	for _, t := range tags {
		t = strings.Trim(strings.TrimSpace(t), ",，;；")
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return strings.Join(out, ",")
}

func (s *Store) GetTask(id int64) (*Task, error) {
	t, err := scanTask(s.db.QueryRow(`SELECT `+taskCols+` FROM tasks WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrTaskNotFound
	}
	return t, err
}

// seen：这个名字以前在 L5 出现过吗（写过记忆、发过或领过任务）。
func (s *Store) seen(name string) bool {
	var n int
	s.db.QueryRow(`SELECT (SELECT count(*) FROM (SELECT 1 FROM entries WHERE caller=? LIMIT 1))
		+ (SELECT count(*) FROM (SELECT 1 FROM tasks WHERE claimed_by=? OR creator=? LIMIT 1))`, name, name, name).Scan(&n)
	return n > 0
}

func (s *Store) AddTask(in TaskInput, creator string) (*TaskAddResult, error) {
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" {
		return nil, fmt.Errorf("任务要有标题（title）")
	}
	if len([]rune(in.Title)) > 200 {
		in.Title = string([]rune(in.Title)[:200])
	}
	if len(in.Body) > 64<<10 || len(in.Payload) > 256<<10 {
		return nil, fmt.Errorf("任务太大：正文最多 64KB、payload 最多 256KB；大文件放别处，这里给路径或链接")
	}
	if len(in.Payload) > 0 && !json.Valid(in.Payload) {
		return nil, fmt.Errorf("payload 不是合法 JSON")
	}
	if in.TTLDays <= 0 {
		in.TTLDays = TaskDefaultTTLDays
	}
	if in.TTLDays > 365 {
		in.TTLDays = 365
	}
	if in.MaxAttempts <= 0 {
		in.MaxAttempts = 3
	}
	in.Assignee, in.Key = strings.TrimSpace(in.Assignee), strings.TrimSpace(in.Key)
	s.wmu.Lock()
	defer s.wmu.Unlock()
	res := &TaskAddResult{}
	if in.Assignee != "" {
		ok := s.seen(in.Assignee)
		res.AssigneeSeen = &ok
	}
	if in.Key != "" { // 同一个发布方、同一个去重键、还没结束的：直接返回原任务
		var id int64
		err := s.db.QueryRow(`SELECT id FROM tasks WHERE creator=? AND dedupe_key=? AND status IN ('open','claimed') LIMIT 1`,
			creator, in.Key).Scan(&id)
		if err == nil {
			t, err := s.GetTask(id)
			if err != nil {
				return nil, err
			}
			res.Task, res.Existed = t, true
			return res, nil
		}
	}
	n := now().Unix()
	var payload any
	if len(in.Payload) > 0 && string(in.Payload) != "null" {
		payload = string(in.Payload)
	}
	r, err := s.db.Exec(`INSERT INTO tasks(title,body,payload,tags,creator,assignee,dedupe_key,priority,max_attempts,
		created_epoch,updated_epoch,expires_epoch) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		in.Title, in.Body, payload, joinTags(in.Tags), creator, in.Assignee, in.Key, in.Priority, in.MaxAttempts,
		n, n, n+int64(in.TTLDays)*86400)
	if err != nil {
		return nil, err
	}
	id, _ := r.LastInsertId()
	t, err := s.GetTask(id)
	if err != nil {
		return nil, err
	}
	res.Task = t
	return res, nil
}

type ClaimOpts struct {
	Worker     string
	Limit      int    // 一次领几个，默认 1，最多 20
	Lease      int    // 租约秒数，默认 600，最多 1 天；到期没回报就重新放回队列
	Tag        string // 只领带这个标签的
	OnlyMine   bool   // 只领点名给自己的，不领谁都能领的
	WaitSecond int    // 没有任务时最多等几秒（长轮询），最多 30
}

// ClaimTasks：原子地领任务。领到的状态变成 claimed，记下领取方和租约。
func (s *Store) ClaimTasks(o ClaimOpts) ([]*Task, error) {
	if strings.TrimSpace(o.Worker) == "" {
		return nil, fmt.Errorf("领任务要表明身份（X-L5-Caller 或 caller）")
	}
	if o.Limit <= 0 {
		o.Limit = 1
	}
	if o.Limit > 20 {
		o.Limit = 20
	}
	if o.Lease <= 0 {
		o.Lease = TaskDefaultLease
	}
	if o.Lease > 86400 {
		o.Lease = 86400
	}
	if o.WaitSecond > 30 {
		o.WaitSecond = 30
	}
	deadline := time.Now().Add(time.Duration(o.WaitSecond) * time.Second)
	for {
		got, err := s.claimOnce(o)
		if err != nil || len(got) > 0 || time.Now().After(deadline) {
			return got, err
		}
		time.Sleep(time.Second)
	}
}

func (s *Store) claimOnce(o ClaimOpts) ([]*Task, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	n := now().Unix()
	s.expireTasksLocked(n)
	q := `SELECT id FROM tasks WHERE expires_epoch > ? AND (status='open' OR (status='claimed' AND lease_epoch <= ?))`
	args := []any{n, n}
	if o.OnlyMine {
		q += ` AND assignee = ?`
		args = append(args, o.Worker)
	} else {
		q += ` AND (assignee = ? OR assignee = '')`
		args = append(args, o.Worker)
	}
	if o.Tag != "" {
		q += ` AND (','||tags||',') LIKE ?`
		args = append(args, "%,"+o.Tag+",%")
	}
	q += ` ORDER BY (assignee = ?) DESC, priority DESC, id LIMIT ?`
	args = append(args, o.Worker, o.Limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	out := []*Task{}
	for _, id := range ids {
		if _, err := s.db.Exec(`UPDATE tasks SET status='claimed', claimed_by=?, claimed_epoch=?, lease_epoch=?,
			attempts=attempts+1, updated_epoch=? WHERE id=?`, o.Worker, n, n+int64(o.Lease), n, id); err != nil {
			return out, err
		}
		if t, err := s.GetTask(id); err == nil {
			out = append(out, t)
		}
	}
	return out, nil
}

// expireTasksLocked：到期没人领的撤下；租约到期、已用完尝试次数的记失败。调用方持有写锁。
func (s *Store) expireTasksLocked(n int64) (expired, failed int64) {
	r, _ := s.db.Exec(`UPDATE tasks SET status='expired', updated_epoch=?, error=CASE WHEN error='' THEN '到期没人领取，自动撤下' ELSE error END
		WHERE status IN ('open','claimed') AND expires_epoch <= ? AND NOT (status='claimed' AND lease_epoch > ?)`, n, n, n)
	if r != nil {
		expired, _ = r.RowsAffected()
	}
	r, _ = s.db.Exec(`UPDATE tasks SET status='failed', updated_epoch=?, done_epoch=?,
		error=CASE WHEN error='' THEN '领取后一直没有回报（租约到期），尝试次数用完' ELSE error END
		WHERE status='claimed' AND lease_epoch <= ? AND attempts >= max_attempts`, n, n, n)
	if r != nil {
		failed, _ = r.RowsAffected()
	}
	return
}

// ExpireTasks：后台定时调。
func (s *Store) ExpireTasks() (int64, int64) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.expireTasksLocked(now().Unix())
}

func (s *Store) mustHold(id int64, worker string) (*Task, error) {
	t, err := s.GetTask(id)
	if err != nil {
		return nil, err
	}
	if t.Status != TaskClaimed {
		return nil, fmt.Errorf("任务 #%d 现在是「%s」，不是已领取状态", id, t.Status)
	}
	if t.ClaimedBy != worker {
		return nil, fmt.Errorf("任务 #%d 是 %s 领的，不是 %s", id, t.ClaimedBy, worker)
	}
	return t, nil
}

// CompleteTask：领取方回报完成。
func (s *Store) CompleteTask(id int64, worker, result string) (*Task, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if _, err := s.mustHold(id, worker); err != nil {
		return nil, err
	}
	n := now().Unix()
	if _, err := s.db.Exec(`UPDATE tasks SET status='done', result=?, error='', done_epoch=?, updated_epoch=? WHERE id=?`,
		result, n, n, id); err != nil {
		return nil, err
	}
	return s.GetTask(id)
}

// FailTask：领取方回报失败。retry=true 且还有尝试次数：放回队列；否则记失败。
func (s *Store) FailTask(id int64, worker, msg string, retry bool) (*Task, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	t, err := s.mustHold(id, worker)
	if err != nil {
		return nil, err
	}
	n := now().Unix()
	if retry && t.Attempts < t.MaxAttempts {
		_, err = s.db.Exec(`UPDATE tasks SET status='open', claimed_by='', lease_epoch=0, error=?, updated_epoch=? WHERE id=?`, msg, n, id)
	} else {
		_, err = s.db.Exec(`UPDATE tasks SET status='failed', error=?, done_epoch=?, updated_epoch=? WHERE id=?`, msg, n, n, id)
	}
	if err != nil {
		return nil, err
	}
	return s.GetTask(id)
}

// ExtendTask：活还没干完，续租约（秒）。
func (s *Store) ExtendTask(id int64, worker string, lease int) (*Task, error) {
	if lease <= 0 {
		lease = TaskDefaultLease
	}
	if lease > 86400 {
		lease = 86400
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if _, err := s.mustHold(id, worker); err != nil {
		return nil, err
	}
	n := now().Unix()
	if _, err := s.db.Exec(`UPDATE tasks SET lease_epoch=?, updated_epoch=? WHERE id=?`, n+int64(lease), n, id); err != nil {
		return nil, err
	}
	return s.GetTask(id)
}

// CancelTask：发布方撤销还没结束的任务（领取方也可以退回：见 FailTask retry）。
func (s *Store) CancelTask(id int64, by, reason string) (*Task, error) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	t, err := s.GetTask(id)
	if err != nil {
		return nil, err
	}
	if t.Creator != by {
		return nil, fmt.Errorf("任务 #%d 是 %s 发布的，只有发布方能撤销", id, t.Creator)
	}
	if t.Status != TaskOpen && t.Status != TaskClaimed {
		return nil, fmt.Errorf("任务 #%d 已经是「%s」，不用撤销", id, t.Status)
	}
	n := now().Unix()
	if _, err := s.db.Exec(`UPDATE tasks SET status='cancelled', error=?, done_epoch=?, updated_epoch=? WHERE id=?`,
		reason, n, n, id); err != nil {
		return nil, err
	}
	return s.GetTask(id)
}

type TaskListOpts struct {
	Status   string // 逗号分隔多个；空 = 全部
	Assignee string
	Creator  string
	Mine     string // 和我有关的：点名给我的、我领的、我发的
	Tag      string
	After    int64 // 翻页：上一页最小的 id（按新到旧）
	Limit    int
}

type TaskList struct {
	Tasks  []*Task        `json:"tasks"`
	Next   int64          `json:"next"` // 0 = 没有更多
	Counts map[string]int `json:"counts"`
}

func (s *Store) ListTasks(o TaskListOpts) (*TaskList, error) {
	if o.Limit <= 0 {
		o.Limit = 50
	}
	if o.Limit > 500 {
		o.Limit = 500
	}
	where, args := []string{"1=1"}, []any{}
	if o.Status != "" {
		var ss []string
		for _, x := range strings.Split(o.Status, ",") {
			if x = strings.TrimSpace(x); x != "" {
				ss = append(ss, "?")
				args = append(args, x)
			}
		}
		if len(ss) > 0 {
			where = append(where, "status IN ("+strings.Join(ss, ",")+")")
		}
	}
	if o.Assignee != "" {
		where = append(where, "assignee = ?")
		args = append(args, o.Assignee)
	}
	if o.Creator != "" {
		where = append(where, "creator = ?")
		args = append(args, o.Creator)
	}
	if o.Mine != "" {
		where = append(where, "(assignee = ? OR claimed_by = ? OR creator = ?)")
		args = append(args, o.Mine, o.Mine, o.Mine)
	}
	if o.Tag != "" {
		where = append(where, "(','||tags||',') LIKE ?")
		args = append(args, "%,"+o.Tag+",%")
	}
	countArgs := append([]any{}, args...)
	if o.After > 0 {
		where = append(where, "id < ?")
		args = append(args, o.After)
	}
	args = append(args, o.Limit+1)
	rows, err := s.db.Query(`SELECT `+taskCols+` FROM tasks WHERE `+strings.Join(where, " AND ")+` ORDER BY id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := &TaskList{Tasks: []*Task{}, Counts: map[string]int{}}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out.Tasks = append(out.Tasks, t)
	}
	if len(out.Tasks) > o.Limit {
		out.Tasks = out.Tasks[:o.Limit]
		out.Next = out.Tasks[len(out.Tasks)-1].ID
	}
	crow, err := s.db.Query(`SELECT status, count(*) FROM tasks WHERE `+strings.Join(where[:len(where)-boolInt(o.After > 0)], " AND ")+
		` GROUP BY status`, countArgs...)
	if err == nil {
		for crow.Next() {
			var st string
			var c int
			crow.Scan(&st, &c)
			out.Counts[st] = c
		}
		crow.Close()
	}
	return out, nil
}
