package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

const (
	consolePageSize     = 80
	consoleQueueSize    = 12
	ConsoleMessageLimit = 4000
)

type Console struct {
	store   *Store
	enabled bool
	status  atomic.Value
	restart chan struct{}
}

type ConsoleEntry struct {
	Sequence   int64  `json:"sequence"`
	RunID      string `json:"runId,omitempty"`
	Kind       string `json:"kind"`
	Source     string `json:"source,omitempty"`
	Text       string `json:"text,omitempty"`
	Tool       string `json:"tool,omitempty"`
	Target     string `json:"target,omitempty"`
	State      string `json:"state,omitempty"`
	StatusCode int    `json:"statusCode,omitempty"`
	At         string `json:"at"`
}

type ConsoleView struct {
	Enabled bool           `json:"enabled"`
	Status  string         `json:"status"`
	Queued  int            `json:"queued"`
	Entries []ConsoleEntry `json:"entries"`
	HasMore bool           `json:"hasMore"`
}

type ConsoleMessage struct {
	ID, Text string
}

var activeConsole atomic.Pointer[Console]

func InstallConsole(store *Store, enabled bool) (*Console, func()) {
	console := &Console{store: store, enabled: enabled, restart: make(chan struct{}, 1)}
	status := "disabled"
	if enabled {
		status = "starting"
	}
	console.SetStatus(status)
	activeConsole.Store(console)
	return console, func() { activeConsole.CompareAndSwap(console, nil) }
}

func CurrentConsole() *Console                       { return activeConsole.Load() }
func (c *Console) SetStatus(status string)           { c.status.Store(status) }
func (c *Console) RestartRequested() <-chan struct{} { return c.restart }

func (c *Console) View(ctx context.Context, scope Scope, after, before int64) (result ConsoleView, caught error) {
	defer try.Return(&caught)
	result = ConsoleView{Enabled: c.enabled, Status: c.status.Load().(string), Entries: []ConsoleEntry{}}
	try.Check(c.store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hermes_console_messages WHERE site_id=? AND data_epoch=? AND state='queued'`,
		scope.SiteID, scope.DataEpoch).Scan(&result.Queued))
	query := `SELECT sequence,run_id,kind,source,text,tool,target,state,status_code,created_at
		FROM hermes_console_events WHERE site_id=? AND data_epoch=?`
	args := []any{scope.SiteID, scope.DataEpoch}
	if after > 0 {
		query += " AND sequence>? ORDER BY sequence LIMIT ?"
		args = append(args, after, consolePageSize+1)
	} else if before > 0 {
		query += " AND sequence<? ORDER BY sequence DESC LIMIT ?"
		args = append(args, before, consolePageSize+1)
	} else {
		query += " ORDER BY sequence DESC LIMIT ?"
		args = append(args, consolePageSize+1)
	}
	rows := try.Value(c.store.db.QueryContext(ctx, query, args...))
	defer rows.Close()
	for rows.Next() {
		if len(result.Entries) == consolePageSize {
			result.HasMore = true
			break
		}
		var entry ConsoleEntry
		try.Check(rows.Scan(&entry.Sequence, &entry.RunID, &entry.Kind, &entry.Source, &entry.Text, &entry.Tool, &entry.Target,
			&entry.State, &entry.StatusCode, &entry.At))
		result.Entries = append(result.Entries, entry)
	}
	if after == 0 {
		for i, j := 0, len(result.Entries)-1; i < j; i, j = i+1, j-1 {
			result.Entries[i], result.Entries[j] = result.Entries[j], result.Entries[i]
		}
	}
	return result, rows.Err()
}

func (c *Console) Send(ctx context.Context, scope Scope, id, text string) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(c == nil || !c.enabled, platform.CodeDependencyUnavailable, false, "本站尚未启用 Hermes")
	text = strings.TrimSpace(text)
	try.RejectIf(!platform.ValidIdentifier(id) || text == "" || !utf8.ValidString(text) || utf8.RuneCountInString(text) > ConsoleMessageLimit, platform.CodeValidation, false, "请输入 1 至 4000 个字符的维护消息")
	tx := try.Value(c.store.db.BeginTx(ctx, nil))
	defer tx.Rollback()
	var previous string
	err := tx.QueryRowContext(ctx, `SELECT text FROM hermes_console_messages WHERE site_id=? AND data_epoch=? AND message_id=?`,
		scope.SiteID, scope.DataEpoch, id).Scan(&previous)
	if err == nil {
		try.RejectIf(previous != text, platform.CodeConflict, false, "消息标识已经用于其他内容")
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var pending int
	try.Check(tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM hermes_console_messages WHERE site_id=? AND data_epoch=? AND state IN('queued','running')`,
		scope.SiteID, scope.DataEpoch).Scan(&pending))
	try.RejectIf(pending >= consoleQueueSize, platform.CodeBudgetExceeded, true, "维护消息队列已满")
	try.Value(tx.ExecContext(ctx, `INSERT INTO hermes_console_messages(site_id,data_epoch,message_id,text,state,created_at) VALUES(?,?,?,?,'queued',?)`,
		scope.SiteID, scope.DataEpoch, id, text, platform.Now()))
	try.Value(insertConsoleEntry(ctx, tx, scope, "", ConsoleEntry{RunID: id, Kind: "message", Source: "chat", State: "queued", Text: text}))
	try.Check(tx.Commit())
	c.store.notify()
	return nil
}

func (c *Console) ForceRestart(ctx context.Context, scope Scope, id string) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(c == nil || !c.enabled, platform.CodeDependencyUnavailable, false, "本站尚未启用 Hermes")
	try.RejectIf(!platform.ValidIdentifier(id), platform.CodeValidation, false, "重启请求缺少操作标识")
	inserted, err := insertConsoleEntry(ctx, c.store.db, scope, "restart/"+id, ConsoleEntry{Kind: "process", State: "restarting"})
	if err != nil || !inserted {
		return err
	}
	c.SetStatus("restarting")
	select {
	case c.restart <- struct{}{}:
	default:
	}
	return nil
}

// Claim 领取排在最前方的管理员消息。执行中断时保留记录，等待管理员决定是否重发。
func (c *Console) Claim(ctx context.Context, scope Scope) (ConsoleMessage, error) {
	var result ConsoleMessage
	err := c.store.db.QueryRowContext(ctx, `UPDATE hermes_console_messages SET state='running' WHERE rowid=(
		SELECT rowid FROM hermes_console_messages WHERE site_id=? AND data_epoch=? AND state='queued' ORDER BY rowid LIMIT 1)
		RETURNING message_id,text`, scope.SiteID, scope.DataEpoch).Scan(&result.ID, &result.Text)
	if errors.Is(err, sql.ErrNoRows) {
		return ConsoleMessage{}, nil
	}
	return result, err
}

// InterruptOrphanedChat 重启 Wiki 后关闭上次执行中断的轮次，保留尚未领取的消息。
func (c *Console) InterruptOrphanedChat(ctx context.Context, scope Scope) (caught error) {
	defer try.Return(&caught)
	tx := try.Value(c.store.db.BeginTx(ctx, nil))
	defer tx.Rollback()
	try.Value(tx.ExecContext(ctx, `INSERT INTO hermes_console_events(site_id,data_epoch,event_key,run_id,kind,source,text,tool,target,state,status_code,created_at)
		SELECT site_id,data_epoch,'',message_id,'run','chat','','','','interrupted',0,? FROM hermes_console_messages
		WHERE site_id=? AND data_epoch=? AND state='running'`, platform.Now(), scope.SiteID, scope.DataEpoch))
	try.Value(tx.ExecContext(ctx, `UPDATE hermes_console_messages SET state='interrupted' WHERE site_id=? AND data_epoch=? AND state='running'`,
		scope.SiteID, scope.DataEpoch))
	return tx.Commit()
}

// Finish 结算一次模型轮次，归还未跨过工具边界的管理员引导。
func (c *Console) Finish(ctx context.Context, scope Scope, runID, source, state, answer string, steered, delivered []string) (caught error) {
	defer try.Return(&caught)
	answer = strings.TrimSpace(answer)
	tx := try.Value(c.store.db.BeginTx(ctx, nil))
	defer tx.Rollback()
	if source == "chat" {
		try.Check(platform.Exec(ctx, tx, `UPDATE hermes_console_messages SET state=? WHERE site_id=? AND data_epoch=? AND message_id=? AND state='running'`,
			state, scope.SiteID, scope.DataEpoch, runID))
	}
	replyOwner := ""
	if state == "completed" {
		if len(delivered) > 0 {
			replyOwner = delivered[len(delivered)-1]
		} else if source == "chat" {
			replyOwner = runID
		}
	}
	for _, id := range steered {
		messageState := state
		if !slices.Contains(delivered, id) {
			messageState = "queued"
		}
		try.Check(platform.Exec(ctx, tx, `UPDATE hermes_console_messages SET state=? WHERE site_id=? AND data_epoch=? AND message_id=? AND state='running'`,
			messageState, scope.SiteID, scope.DataEpoch, id))
		entry := ConsoleEntry{RunID: id, Kind: "run", Source: "chat", State: messageState}
		if messageState == "completed" && replyOwner != "" && replyOwner != id {
			entry.Target = replyOwner
		} else if messageState != "completed" && messageState != "queued" {
			entry.Text = answer
		}
		try.Value(insertConsoleEntry(ctx, tx, scope, "", entry))
	}
	if answer != "" && replyOwner != "" {
		try.Value(insertConsoleEntry(ctx, tx, scope, "", ConsoleEntry{RunID: replyOwner, Kind: "reply", Source: "chat", State: state, Text: answer}))
	}
	runText := ""
	if state != "completed" || replyOwner == "" {
		runText = answer
	}
	try.Value(insertConsoleEntry(ctx, tx, scope, "", ConsoleEntry{RunID: runID, Kind: "run", Source: source, State: state, Text: runText}))
	// 定期收缩工具流水，保留管理员对话及轮次结果。
	try.Value(tx.ExecContext(ctx, `DELETE FROM hermes_console_events WHERE site_id=? AND data_epoch=? AND kind='tool'
		AND sequence<(SELECT sequence FROM hermes_console_events WHERE site_id=? AND data_epoch=? AND kind='tool'
		ORDER BY sequence DESC LIMIT 1 OFFSET 2000)`, scope.SiteID, scope.DataEpoch, scope.SiteID, scope.DataEpoch))
	return tx.Commit()
}

func (c *Console) Record(scope Scope, entry ConsoleEntry) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = insertConsoleEntry(ctx, c.store.db, scope, "", entry)
}

type consoleWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func insertConsoleEntry(ctx context.Context, db consoleWriter, scope Scope, key string, entry ConsoleEntry) (_ bool, caught error) {
	defer try.Return(&caught)
	result := try.Value(db.ExecContext(ctx, `INSERT INTO hermes_console_events(site_id,data_epoch,event_key,run_id,kind,source,text,tool,target,state,status_code,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`, scope.SiteID, scope.DataEpoch, key, entry.RunID, entry.Kind, entry.Source,
		entry.Text, entry.Tool, entry.Target, entry.State, entry.StatusCode, platform.Now()))
	n, err := result.RowsAffected()
	return n == 1, err
}

// defaults 仅由各模块装配时注册；版本零是随程序交付的初始提示词。
var defaults = map[string]string{}

func RegisterPrompt(name, body string) string {
	defaults[name] = body
	return name
}

type PromptVersion struct {
	Name      string `json:"name"`
	Version   int    `json:"version"`
	Body      string `json:"body"`
	CreatedAt string `json:"createdAt,omitempty"`
	Active    bool   `json:"active"`
}

func (s *Store) Prompt(ctx context.Context, name string, version *int) (_ PromptVersion, caught error) {
	defer try.Return(&caught)
	body, found := defaults[name]
	try.RejectIf(!found, platform.CodeNotFound, false, "提示词未登记")
	active := 0
	err := s.db.QueryRowContext(ctx, "SELECT version FROM active_prompts WHERE name=?", name).Scan(&active)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return PromptVersion{}, err
	}
	selected := active
	if version != nil {
		selected = *version
	}
	result := PromptVersion{Name: name, Version: selected, Body: body, Active: active == selected}
	if selected != 0 {
		err = s.db.QueryRowContext(ctx, "SELECT body,created_at FROM prompt_versions WHERE name=? AND version=?", name, selected).Scan(&result.Body, &result.CreatedAt)
		try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "提示词版本不存在")
		try.Check(err)
	}
	return result, nil
}

func PromptNames() []string {
	names := make([]string, 0, len(defaults))
	for name := range defaults {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

var promptTokenPattern = regexp.MustCompile(`\{\{[A-Za-z0-9_.-]+\}\}`)

func (s *Store) DraftPrompt(ctx context.Context, name, body string) (PromptVersion, error) {
	defaultBody, ok := defaults[name]
	if !ok || len(body) > 32000 || strings.TrimSpace(body) == "" {
		return PromptVersion{}, platform.NewError(platform.CodeValidation, false, "提示词名称或正文不合法")
	}
	for _, token := range promptTokenPattern.FindAllString(defaultBody, -1) {
		if !strings.Contains(body, token) {
			return PromptVersion{}, platform.NewError(platform.CodeValidation, false, "提示词缺少必需占位符 %s", token)
		}
	}
	result := PromptVersion{Name: name, Body: body, CreatedAt: platform.Now()}
	err := s.db.QueryRowContext(ctx, `INSERT INTO prompt_versions(name,version,body,created_at)
		SELECT ?,COALESCE(MAX(version),0)+1,?,? FROM prompt_versions WHERE name=? RETURNING version`,
		name, body, result.CreatedAt, name).Scan(&result.Version)
	return result, err
}

// ActivatePrompt 使用当前版本作并发比较。启用任一历史版本即为回滚。
func (s *Store) ActivatePrompt(ctx context.Context, name string, expected, version int) (_ PromptVersion, caught error) {
	defer try.Return(&caught)
	selected := try.Value(s.Prompt(ctx, name, &version))
	tx := try.Value(s.db.BeginTx(ctx, nil))
	defer tx.Rollback()
	current := 0
	err := tx.QueryRowContext(ctx, "SELECT version FROM active_prompts WHERE name=?", name).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return PromptVersion{}, err
	}
	try.RejectIf(current != expected, platform.CodeVersionMismatch, false, "提示词已被另一次操作修改")
	if version == 0 {
		err = platform.Exec(ctx, tx, "DELETE FROM active_prompts WHERE name=?", name)
	} else {
		err = platform.Exec(ctx, tx, `INSERT INTO active_prompts(name,version) VALUES(?,?)
			ON CONFLICT(name) DO UPDATE SET version=excluded.version`, name, version)
	}
	try.Check(err)
	selected.Active = true
	return selected, tx.Commit()
}

type promptRunKey struct{}

type promptRun struct {
	mu      sync.Mutex
	prompts map[string]PromptVersion
}

// WithPromptRun 在一次执行内固定各提示词版本，故障发生时把版本写进信箱。
func WithPromptRun(ctx context.Context) context.Context {
	return context.WithValue(ctx, promptRunKey{}, &promptRun{prompts: map[string]PromptVersion{}})
}

func UsePrompt(ctx context.Context, name string) (PromptVersion, error) {
	run, _ := ctx.Value(promptRunKey{}).(*promptRun)
	if run != nil {
		run.mu.Lock()
		defer run.mu.Unlock()
		if existing, ok := run.prompts[name]; ok {
			return existing, nil
		}
	}
	prompt := PromptVersion{Name: name, Body: defaults[name], Active: true}
	if store := installed.Load(); store != nil {
		var err error
		prompt, err = store.Prompt(ctx, name, nil)
		if err != nil {
			return PromptVersion{}, err
		}
	}
	if run != nil {
		run.prompts[name] = prompt
	}
	return prompt, nil
}

func PromptVersions(ctx context.Context) map[string][]int {
	run, _ := ctx.Value(promptRunKey{}).(*promptRun)
	if run == nil {
		return nil
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	result := make(map[string][]int, len(run.prompts))
	for name, prompt := range run.prompts {
		result[name] = []int{prompt.Version}
	}
	return result
}

func Render(body string, values ...string) string {
	return strings.NewReplacer(values...).Replace(body)
}
