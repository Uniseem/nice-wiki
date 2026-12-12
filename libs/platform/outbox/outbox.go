// Package outbox 在业务事务内登记outbox事件并提供转发循环。
//
// 事件只经jobs中转：生产方在业务事务内写outbox，事务提交后由
// RunRelay转交jobs:publishEvent，确认后才标记relayed。
package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/try"
)

// SchemaSQL outbox表结构；各服务在启动时以platform为准建表，
// 不在SQL迁移中复制定义，避免与库行为漂移。
const SchemaSQL = `CREATE TABLE IF NOT EXISTS nw_outbox (
	event_id        TEXT PRIMARY KEY,
	event_type      TEXT NOT NULL,
	event_version   INTEGER NOT NULL,
	producer        TEXT NOT NULL,
	subject_id      TEXT NOT NULL,
	revision        INTEGER NOT NULL,
	occurred_at     TEXT NOT NULL,
	data_epoch      TEXT NOT NULL,
	payload         BLOB NOT NULL,
	payload_hash    TEXT NOT NULL,
	state           TEXT NOT NULL DEFAULT 'pending',
	attempts        INTEGER NOT NULL DEFAULT 0,
	next_attempt_at TEXT NOT NULL,
	lease_until     TEXT NOT NULL DEFAULT '',
	quarantine_note TEXT NOT NULL DEFAULT ''
)`
const schemaIndexSQL = `CREATE INDEX IF NOT EXISTS idx_nw_outbox_due ON nw_outbox (state, next_attempt_at)`

// EnsureSchema 创建outbox表与索引；幂等。
func EnsureSchema(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, SchemaSQL); err != nil {
		return platform.NewError(platform.CodeInternal, true, "创建outbox表失败")
	}
	if _, err := db.ExecContext(ctx, schemaIndexSQL); err != nil {
		return platform.NewError(platform.CodeInternal, true, "创建outbox索引失败")
	}
	return nil
}

// insertSQL 与业务事务共用同一连接提交；事务回滚则事件不存在。
const insertSQL = `INSERT INTO nw_outbox
	(event_id, event_type, event_version, producer, subject_id, revision, occurred_at, data_epoch, payload, payload_hash, state, attempts, next_attempt_at, lease_until, quarantine_note)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', 0, ?, '', '')`

// EnqueueEvent 在业务事务内登记outbox事件：
// 校验信封与载荷不含正文、密钥、IP，按eventId唯一插入pending行，
// 随调用方业务事务一起提交。同eventId同hash幂等成功，异hash返回CONFLICT。
func EnqueueEvent(tx platform.Tx, envelope platform.EventEnvelope) (caught error) {
	defer try.Return(&caught)
	try.Check(validateEnvelope(envelope))
	payloadHash := platform.HashBytes(envelope.Payload)
	now := platform.Now()
	insert := func() error {
		_, err := tx.ExecContext(context.Background(), insertSQL,
			envelope.EventID, envelope.EventType, envelope.EventVersion, envelope.Producer,
			envelope.SubjectID, envelope.Revision, envelope.OccurredAt, envelope.DataEpoch,
			[]byte(envelope.Payload), payloadHash, now)
		return err
	}
	if err := insert(); err != nil {
		try.RejectIf(!isUniqueViolation(err), platform.CodeInternal, true, "写入outbox失败")
	}
	existing := try.Value(storedHash(tx, envelope.EventID))
	try.RejectIf(existing != payloadHash, platform.CodeConflict, false, "同eventId的事件已存在且内容不同")
	return nil
}

const storedHashSQL = `SELECT payload_hash FROM nw_outbox WHERE event_id = ?`

// storedHash 读取已登记事件的载荷哈希；行不存在返回空哈希。
func storedHash(tx platform.Tx, eventID platform.Identifier) (platform.Hash, error) {
	var existing platform.Hash
	err := tx.QueryRowContext(context.Background(), storedHashSQL, eventID).Scan(&existing)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", platform.NewError(platform.CodeInternal, true, "读取outbox失败")
	}
	return existing, nil
}

// validateEnvelope 校验信封字段完整且载荷为合法JSON；
// 载荷必须符合生产方events.json登记的schema，由生产方装配侧保证。
func validateEnvelope(envelope platform.EventEnvelope) error {
	switch {
	case !platform.ValidIdentifier(envelope.EventID),
		envelope.EventType == "",
		envelope.EventVersion < 1,
		envelope.Producer == "",
		!platform.ValidIdentifier(envelope.SubjectID),
		envelope.Revision < 0,
		envelope.DataEpoch == "":
		return platform.NewError(platform.CodeValidation, false, "事件信封不完整")
	}
	if _, err := platform.ParseTimestamp(envelope.OccurredAt); err != nil {
		return platform.NewError(platform.CodeValidation, false, "事件发生时间不合法")
	}
	if !json.Valid(envelope.Payload) {
		return platform.NewError(platform.CodeValidation, false, "事件载荷不是合法JSON")
	}
	return nil
}

// Store 是OutboxStore的SQLite默认实现；与业务库同库。
type Store struct {
	ensure sync.Once
	db     *sql.DB
}

// NewStore 构造默认outbox存储。
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// claimSQL 按提交顺序领取到期pending行并写入30秒行租约。
const claimSQL = `UPDATE nw_outbox SET lease_until = ?
WHERE event_id IN (
	SELECT event_id FROM nw_outbox
	WHERE state = 'pending' AND next_attempt_at <= ?
		AND (lease_until = '' OR lease_until <= ?)
	ORDER BY rowid LIMIT ?
) RETURNING event_id, event_type, event_version, producer, subject_id, revision,
	occurred_at, data_epoch, payload, payload_hash, state, attempts, next_attempt_at`

func (s *Store) ClaimBatch(ctx context.Context, limit int, lease time.Duration) (_ []platform.OutboxRow, caught error) {
	defer try.Return(&caught)
	now := platform.Now()
	until := platform.Timestamp(time.Now().Add(lease).UTC().Format(time.RFC3339Nano))
	rows, err := s.db.QueryContext(ctx, claimSQL, until, now, now, limit)
	try.RejectIf(err != nil, platform.CodeInternal, true, "领取outbox失败")
	defer rows.Close()
	var claimed []platform.OutboxRow
	for rows.Next() {
		var row platform.OutboxRow
		var payload []byte
		try.RejectIf(rows.Scan(&row.EventID, &row.EventType, &row.EventVersion, &row.Producer,
			&row.SubjectID, &row.Revision, &row.OccurredAt, &row.DataEpoch,
			&payload, &row.PayloadHash, &row.State, &row.Attempts, &row.NextAttemptAt) != nil, platform.CodeInternal, true, "读取outbox行失败")
		row.Payload = payload
		claimed = append(claimed, row)
	}
	try.RejectIf(rows.Err() != nil, platform.CodeInternal, true, "遍历outbox失败")
	return claimed, nil
}

const markRelayedSQL = `UPDATE nw_outbox SET state = 'relayed', lease_until = '' WHERE event_id IN `

// MarkRelayed 批量确认已提交给jobs的行。
func (s *Store) MarkRelayed(ctx context.Context, eventIDs []platform.Identifier) error {
	if len(eventIDs) == 0 {
		return nil
	}
	query := markRelayedSQL + placeholders(len(eventIDs))
	args := make([]any, 0, len(eventIDs))
	for _, id := range eventIDs {
		args = append(args, id)
	}
	if _, err := s.db.ExecContext(ctx, query, args...); err != nil {
		return platform.NewError(platform.CodeInternal, true, "标记relayed失败")
	}
	return nil
}

const releaseSQL = `UPDATE nw_outbox
SET lease_until = '', attempts = ?, next_attempt_at = ?
WHERE event_id = ?`

// ReleaseForRetry 释放租约并按退避安排下次转发。
func (s *Store) ReleaseForRetry(ctx context.Context, eventID platform.Identifier, attempts int, next time.Duration) error {
	at := platform.Timestamp(time.Now().Add(next).UTC().Format(time.RFC3339Nano))
	if _, err := s.db.ExecContext(ctx, releaseSQL, attempts, at, eventID); err != nil {
		return platform.NewError(platform.CodeInternal, true, "更新outbox重试计划失败")
	}
	return nil
}

const quarantineSQL = `UPDATE nw_outbox SET state = 'quarantined', lease_until = '', quarantine_note = ? WHERE event_id = ?`

// Quarantine 隔离同eventId异hash或信封非法的行，不丢弃。
func (s *Store) Quarantine(ctx context.Context, eventID platform.Identifier, reason string) error {
	if _, err := s.db.ExecContext(ctx, quarantineSQL, reason, eventID); err != nil {
		return platform.NewError(platform.CodeInternal, true, "隔离outbox行失败")
	}
	return nil
}

const discardSQL = `UPDATE nw_outbox SET state = 'discarded', lease_until = ''
WHERE state IN ('pending','quarantined') AND data_epoch <> ?`

// DiscardOtherEpochs 撤销旧代pending/quarantine活动资格并保留完整行审计；恢复换入后调用。
func (s *Store) DiscardOtherEpochs(ctx context.Context, epoch platform.Identifier) (int64, error) {
	// 转发循环总是先走这里；表还不存在（本域尚无事件产出）时顺手建好。
	s.ensure.Do(func() {
		setup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = EnsureSchema(setup, s.db)
	})
	result, err := s.db.ExecContext(ctx, discardSQL, epoch)
	if err != nil {
		if os.Getenv("NW_DEBUG") != "" {
			fmt.Fprintf(os.Stderr, "隔离旧代outbox原始错误：%v\n", err)
		}
		return 0, platform.NewError(platform.CodeInternal, true, "隔离旧代outbox失败")
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, platform.NewError(platform.CodeInternal, true, "统计旧代outbox失败")
	}
	return count, nil
}

const discardOneSQL = `UPDATE nw_outbox SET state = 'discarded', lease_until = ''
WHERE event_id = ? AND state = 'pending' AND data_epoch <> ?`

// Discard 丢弃单个不属于当前代的pending行。
func (s *Store) Discard(ctx context.Context, eventID, epoch platform.Identifier) error {
	if _, err := s.db.ExecContext(ctx, discardOneSQL, eventID, epoch); err != nil {
		return platform.NewError(platform.CodeInternal, true, "丢弃旧代outbox行失败")
	}
	return nil
}

func placeholders(n int) string {
	out := "("
	for i := 0; i < n; i++ {
		if i > 0 {
			out += ","
		}
		out += "?"
	}
	return out + ")"
}

// isUniqueViolation 识别唯一约束冲突；SQLite驱动错误串均含此标记。
func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// 转发循环参数边界与退避上限。
const (
	maxBatchLimit  = 100
	minPollMillis  = 100
	maxPollMillis  = 10000
	rowLease       = 30 * time.Second
	backoffCap     = 60 * time.Second
	quarantineNote = "同eventId异hash或信封非法"
)

// RunRelay 是outbox转发循环的通用实现：
// 按提交顺序以30秒行租约领取pending行，逐条调用jobs:publishEvent，
// 确认后标relayed；失败按1/2/4秒退避（上限60秒）；同eventId异hash
// 或信封非法标记为 quarantined。
// 清理旧代事件的投递资格。ctx取消即退出。
func RunRelay(ctx context.Context, store platform.OutboxStore, client platform.EventPublisher, config platform.RelayConfig) error {
	if config.PollMillis < minPollMillis || config.PollMillis > maxPollMillis {
		return platform.NewError(platform.CodeValidation, false, "outbox轮询间隔不合法")
	}
	poll := time.Duration(config.PollMillis) * time.Millisecond
	for {
		if ctx.Err() != nil {
			return nil
		}
		_, err := RunRelayBatch(ctx, store, client, config)
		var failure *platform.Error
		if errors.As(err, &failure) && failure.Code == platform.CodeValidation {
			return err
		}
		if !sleepContext(ctx, poll) {
			return nil
		}
	}
}

// relayWriteContext 每次IO前读取最新运行权威和control窗口；未知不得改active。
// 后台控制请求设置本次IO截止，保留父ctx的更早取消及原费用根。
func relayWriteContext(ctx context.Context, config platform.RelayConfig) (context.Context, platform.RuntimeView, context.CancelFunc, error) {
	return lifecycle.NewWriteContext(ctx, config.Runtime)
}

// PublishClient 与生成的原始Jobs客户端同形，不要求虚假的租约方法。
type PublishClient interface {
	PublishEvent(context.Context, any, string) (json.RawMessage, error)
}

type eventPublisher struct{ client PublishClient }

// NewEventPublisher 只适配版本化publishEvent，使用eventId作为请求幂等键。
func NewEventPublisher(client PublishClient) platform.EventPublisher {
	return eventPublisher{client: client}
}

func (p eventPublisher) PublishEvent(ctx context.Context, event platform.EventEnvelope) (caught error) {
	defer try.Return(&caught)
	op, ok := platform.OperationContextFrom(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, false, "事件转发缺少可信操作上下文")
	try.RejectIf(op.RootOperationID != event.EventID, platform.CodeIntegrityError, false, "事件转发必须使用已绑定的event控制根")
	op.OperationID = event.EventID
	op.DataEpoch = event.DataEpoch
	ctx = platform.WithOperationContext(ctx, op)
	raw := try.Value(p.client.PublishEvent(ctx, struct {
		Event platform.EventEnvelope `json:"event"`
	}{event}, event.EventID))
	var result struct {
		Accepted bool   `json:"accepted"`
		EventID  string `json:"eventId"`
	}
	try.RejectIf(json.Unmarshal(raw, &result) != nil || !result.Accepted || result.EventID != event.EventID, platform.CodeDependencyUnavailable, true, "事件接收回执与请求不一致")
	return nil
}

// RunRelayBatch领取并处理一批已提交事件；每次写入都重新取得安全窗口。
func RunRelayBatch(ctx context.Context, store platform.OutboxStore, client platform.EventPublisher, config platform.RelayConfig) (_ platform.RelayBatchResult, caught error) {
	defer try.Return(&caught)
	// 未提供额外准入的服务仍在写入前核对权威状态和写窗口。
	if config.AdmitBatch == nil {
		config.AdmitBatch = func(ctx context.Context) (context.Context, func(), error) { return ctx, func() {}, nil }
	}
	if config.BindEventScope == nil {
		// 每个事件以自己的 eventId 作操作根，jobs 才能按事件幂等接收。
		config.BindEventScope = func(ctx context.Context, row platform.OutboxRow) (context.Context, func(), error) {
			if op, ok := platform.OperationContextFrom(ctx); ok {
				op.RootOperationID = row.EventID
				op.OperationID = row.EventID
				ctx = platform.WithOperationContext(ctx, op)
			}
			return ctx, func() {}, nil
		}
	}
	try.RejectIf(config.BatchLimit < 1 || config.BatchLimit > maxBatchLimit || config.Runtime == nil, platform.CodeValidation, false, "outbox转发参数或写窗口未装配")
	scoped, releaseScope := try.Pair(config.AdmitBatch(ctx))
	defer releaseScope()
	ctx = scoped
	work, view, cancel, err := relayWriteContext(ctx, config)
	try.Check(err)
	_, err = store.DiscardOtherEpochs(work, view.DataEpoch)
	cancel()
	try.Check(err)
	work, _, cancel, err = relayWriteContext(ctx, config)
	try.Check(err)
	rows, err := store.ClaimBatch(work, config.BatchLimit, rowLease)
	cancel()
	try.Check(err)
	result := platform.RelayBatchResult{Pending: int64(len(rows))}
	for _, row := range rows {
		if err := func() (caught error) {
			defer try.Return(&caught)
			eventContext, releaseEvent := try.Pair(config.BindEventScope(ctx, row))
			defer releaseEvent()
			ctx := eventContext

			work, view, cancel, err := relayWriteContext(ctx, config)
			try.Check(err)
			if row.DataEpoch != view.DataEpoch {
				err = store.Discard(work, row.EventID, view.DataEpoch)
				cancel()
				try.Check(err)
				result.Pending--
				return nil
			}
			publishErr := client.PublishEvent(work, envelopeOf(row))
			if publishErr != nil && os.Getenv("NW_DEBUG") != "" {
				fmt.Fprintf(os.Stderr, "事件转发失败 type=%s：%v\n", row.EventType, publishErr)
			}
			cancel()
			// 网络调用后重新核对窗口，不能在安全截止后写确认或重试状态。
			work, view, cancel, err = relayWriteContext(ctx, config)
			try.Check(err)
			if row.DataEpoch != view.DataEpoch {
				err = store.Discard(work, row.EventID, view.DataEpoch)
				result.Pending--
			} else {
				switch {
				case publishErr == nil:
					err = store.MarkRelayed(work, []platform.Identifier{row.EventID})
					result.Relayed++
					result.Pending--
				case isQuarantineable(publishErr):
					err = store.Quarantine(work, row.EventID, quarantineNote)
					result.Quarantined++
					result.Pending--
				default:
					err = store.ReleaseForRetry(work, row.EventID, row.Attempts+1, backoff(row.Attempts+1))
				}
			}
			cancel()
			try.Check(err)
			return nil
		}(); err != nil {
			return platform.RelayBatchResult{}, err
		}
	}
	return result, nil
}

// envelopeOf 从outbox行还原事件信封。
func envelopeOf(row platform.OutboxRow) platform.EventEnvelope {
	return platform.EventEnvelope{
		EventID:      row.EventID,
		EventType:    row.EventType,
		EventVersion: row.EventVersion,
		Producer:     row.Producer,
		SubjectID:    row.SubjectID,
		Revision:     row.Revision,
		OccurredAt:   row.OccurredAt,
		DataEpoch:    row.DataEpoch,
		Payload:      row.Payload,
	}
}

// isQuarantineable 同eventId异hash（CONFLICT）与信封非法（VALIDATION）
// 属于永久性问题，隔离不重试。
func isQuarantineable(err error) bool {
	var libErr *platform.Error
	if errors.As(err, &libErr) {
		return libErr.Code == platform.CodeConflict || libErr.Code == platform.CodeValidation
	}
	return false
}

// backoff 计算1/2/4秒…指数退避，上限60秒。
func backoff(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	shift := attempts - 1
	if shift > 6 {
		shift = 6
	}
	delay := time.Second << uint(shift)
	if delay > backoffCap {
		delay = backoffCap
	}
	return delay
}

// sleepContext 等待d或ctx取消；返回false表示已取消。
func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
