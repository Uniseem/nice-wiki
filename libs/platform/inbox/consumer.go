// Package inbox 实现事件处理函数的去重与事件订阅循环。
//
// 处理函数在本地事务内调用ClaimInbox完成eventId去重与低修订拒绝，
// 提交后由订阅循环确认；未确认投递到期由jobs重投。
package inbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hash/fnv"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

const (
	maxEvents      = 64
	maxInFlightCap = 16
	subscribeRetry = 2 * time.Second
	holdPause      = time.Second
)

// ErrEventSkipped由本域handler在已确认重复或无须应用时返回，仍由平台确认。
var ErrEventSkipped = errors.New("事件已处理或无须应用")

// RunConsumer保留只返回error的调用方式；无需实现无关worker端口。
func RunConsumer(ctx context.Context, client platform.EventConsumerClient, config platform.ConsumerConfig, handlers platform.EventHandlerRegistry) error {
	_, err := RunConsumerWithResult(ctx, client, config, handlers)
	return err
}

// RunConsumerWithResult退出时等待分片结束，再返回实际累计计数。
func RunConsumerWithResult(ctx context.Context, client platform.EventConsumerClient, config platform.ConsumerConfig, handlers platform.EventHandlerRegistry) (result platform.ConsumerRunResult, err error) {
	// 未提供额外准入时仍在订阅、处理和确认前检查运行状态。
	passthrough := func(ctx context.Context) (context.Context, func(), error) { return ctx, func() {}, nil }
	if config.AdmitBatch == nil {
		config.AdmitBatch = passthrough
	}
	if config.AdmitDelivery == nil {
		config.AdmitDelivery = passthrough
	}
	if client == nil || config.ConsumerID == "" || config.Runtime == nil || config.ValidatePayload == nil || len(config.Events) < 1 || len(config.Events) > maxEvents || config.MaxInFlight < 1 || config.MaxInFlight > maxInFlightCap {
		return result, platform.NewError(platform.CodeValidation, false, "订阅配置或真实运行依赖不完整")
	}
	subscribed := map[string]bool{}
	for _, event := range config.Events {
		parts := strings.Split(event, "@")
		if len(parts) != 2 || parts[0] == "" {
			return result, platform.NewError(platform.CodeValidation, false, "订阅事件必须为名称@版本")
		}
		version, parseErr := strconv.Atoi(parts[1])
		if parseErr != nil || version < 1 || handlers.Handler(parts[0]) == nil || subscribed[event] {
			return result, platform.NewError(platform.CodeValidation, false, "订阅事件版本、handler或唯一性不合法")
		}
		subscribed[event] = true
	}
	c := &consumerLoop{client: client, config: config, subscribed: subscribed, handlers: handlers, queues: make([]chan consumerDelivery, config.MaxInFlight), dones: make([]chan struct{}, config.MaxInFlight)}
	c.start(ctx)
	defer func() {
		c.stop()
		result = platform.ConsumerRunResult{Acknowledged: c.acknowledged.Load(), Skipped: c.skipped.Load(), Failed: c.failed.Load()}
	}()
	lastID := ""
	for {
		if ctx.Err() != nil {
			return result, nil
		}
		view, err := config.Runtime(ctx)
		if err != nil || !view.Running() {
			if !sleep(ctx, holdPause) {
				return result, nil
			}
			continue
		}
		call, cancel := c.operation(ctx, view.DataEpoch, config.ConsumerID)
		batch, releaseBatch, scopeErr := config.AdmitBatch(call)
		if scopeErr != nil {
			cancel()
			if !sleep(ctx, holdPause) {
				return result, nil
			}
			continue
		}
		call = batch
		stream, openErr := client.SubscribeEvents(call, config.ConsumerID, lastID)
		if openErr != nil {
			cancel()
			releaseBatch()
			if ctx.Err() != nil {
				return result, nil
			}
			if isConfigRejected(openErr) {
				return result, openErr
			}
			if !sleep(ctx, subscribeRetry) {
				return result, nil
			}
			continue
		}
		held := c.dispatch(ctx, call, stream, &lastID)
		_ = stream.Close()
		cancel()
		releaseBatch()
		if ctx.Err() != nil {
			return result, nil
		}
		if held && !sleep(ctx, holdPause) {
			return result, nil
		}
	}
}

type consumerDelivery struct {
	event platform.EventEnvelope
	ctx   context.Context
	done  func()
}

type consumerLoop struct {
	client       platform.EventConsumerClient
	config       platform.ConsumerConfig
	subscribed   map[string]bool
	handlers     platform.EventHandlerRegistry
	queues       []chan consumerDelivery
	dones        []chan struct{}
	acknowledged atomic.Int64
	skipped      atomic.Int64
	failed       atomic.Int64
}

func (c *consumerLoop) start(ctx context.Context) {
	for i := range c.queues {
		c.queues[i] = make(chan consumerDelivery, 1)
		c.dones[i] = make(chan struct{})
		go c.worker(ctx, i)
	}
}
func (c *consumerLoop) stop() {
	for i := range c.queues {
		close(c.queues[i])
		<-c.dones[i]
	}
}
func (c *consumerLoop) worker(ctx context.Context, index int) {
	defer close(c.dones[index])
	for delivery := range c.queues[index] {
		c.process(delivery.ctx, delivery.event)
		delivery.done()
	}
}
func (c *consumerLoop) queueFor(subject string) chan consumerDelivery {
	h := fnv.New32a()
	_, _ = h.Write([]byte(subject))
	return c.queues[h.Sum32()%uint32(len(c.queues))]
}

// operation每次IO建立新截止与当前代次；不转发启动时的委托凭证。
func (c *consumerLoop) operation(ctx context.Context, epoch, root string) (context.Context, context.CancelFunc) {
	work, cancel := context.WithTimeout(platform.WithPortalProof(ctx, ""), 30*time.Second)
	deadline, _ := work.Deadline()
	id := platform.NewIdentifier()
	if root == "" {
		root = id
	}
	site := c.config.SiteID
	if site == "" {
		site = "system"
	}
	until := deadline.UTC().Format(time.RFC3339Nano)
	op := platform.OperationContext{RequestID: id, OperationID: id, RootOperationID: root, CallerService: c.config.ConsumerID, DataEpoch: epoch, Deadline: until, CostClass: platform.CostClassBackground, Actor: platform.AuthContext{Kind: "service", SubjectID: c.config.ConsumerID, SiteID: site, ExpiresAt: until, Grants: []string{}}}
	return platform.WithOperationContext(work, op), cancel
}
func (c *consumerLoop) dispatch(parent context.Context, ctx context.Context, stream platform.EventStream, lastID *string) bool {
	for {
		event, err := stream.Next(ctx)
		if err != nil {
			return false
		}
		*lastID = stream.LastID()
		decision := c.classify(ctx, event)
		if decision == outcomeHold {
			return true
		}
		if decision == outcomeFailed {
			c.failed.Add(1)
			continue
		}
		work, cancelDelivery := c.operation(parent, event.DataEpoch, event.EventID)
		scoped, release, scopeErr := c.config.AdmitDelivery(work)
		if scopeErr != nil {
			cancelDelivery()
			return true
		}
		delivery := consumerDelivery{event: event, ctx: scoped, done: func() { cancelDelivery(); release() }}
		if decision == outcomeSkipped {
			c.acknowledge(scoped, event, true)
			delivery.done()
			continue
		}
		select {
		case c.queueFor(event.SubjectID) <- delivery:
		case <-ctx.Done():
			delivery.done()
			return false
		}
	}
}
func (c *consumerLoop) acknowledge(ctx context.Context, event platform.EventEnvelope, skipped bool) {
	view, err := c.config.Runtime(ctx)
	if err != nil || !view.Running() {
		c.failed.Add(1)
		return
	}
	work, cancel := c.operation(ctx, view.DataEpoch, event.EventID)
	defer cancel()
	if c.client.AcknowledgeEvent(work, c.config.ConsumerID, event.EventID) != nil {
		c.failed.Add(1)
		return
	}
	if skipped {
		c.skipped.Add(1)
	} else {
		c.acknowledged.Add(1)
	}
}
func (c *consumerLoop) process(ctx context.Context, event platform.EventEnvelope) {
	view, err := c.config.Runtime(ctx)
	if err != nil || !view.Running() || event.DataEpoch != view.DataEpoch {
		c.failed.Add(1)
		return
	}
	work, cancel := c.operation(ctx, view.DataEpoch, event.EventID)
	err = c.handlers.Handler(event.EventType)(work, platform.EventDelivery{Envelope: event})
	cancel()
	if err != nil && !errors.Is(err, ErrEventSkipped) {
		c.failed.Add(1)
		return
	}
	c.acknowledge(ctx, event, errors.Is(err, ErrEventSkipped))
}

type outcome int

const (
	outcomeProcess outcome = iota
	outcomeSkipped
	outcomeHold
	outcomeFailed
)

func (c *consumerLoop) classify(ctx context.Context, event platform.EventEnvelope) outcome {
	if validateEnvelope(event) != nil || !c.subscribed[eventKey(event.EventType, event.EventVersion)] {
		return outcomeFailed
	}
	view, err := c.config.Runtime(ctx)
	if err != nil || !view.Running() {
		return outcomeHold
	}
	if event.DataEpoch != view.DataEpoch {
		return outcomeHold
	}
	if c.config.ValidatePayload(event.EventType, event.EventVersion, event.Payload) != nil {
		return outcomeFailed
	}
	return outcomeProcess
}
func eventKey(name string, version int) string { return name + "@" + strconv.Itoa(version) }

func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
func isConfigRejected(err error) bool {
	var problem *platform.Error
	return errors.As(err, &problem) && (problem.Code == platform.CodeValidation || problem.Code == platform.CodeForbidden || problem.Code == platform.CodeNotFound || problem.Code == platform.CodeUnauthenticated)
}

// RawEventClient与生成的JobsClient同形，不伪造任务领取/租约方法。
type RawEventClient interface {
	SubscribeEvents(context.Context, string, ...url.Values) (platform.EventStream, error)
	AcknowledgeEvent(context.Context, string, any, string) (json.RawMessage, error)
}
type eventConsumer struct {
	raw         RawEventClient
	validateAck func(json.RawMessage) error
}

// NewEventConsumer只装配生产方严格确认schema，不执行网络请求。
func NewEventConsumer(raw RawEventClient, validateAck func(json.RawMessage) error) (platform.EventConsumerClient, error) {
	if raw == nil || validateAck == nil {
		return nil, platform.NewError(platform.CodeValidation, false, "事件客户端或确认schema未装配")
	}
	return &eventConsumer{raw, validateAck}, nil
}
func (c *eventConsumer) SubscribeEvents(ctx context.Context, consumerID, lastID string) (platform.EventStream, error) {
	return c.raw.SubscribeEvents(ctx, lastID, url.Values{"consumerId": {consumerID}, "mode": {"durable"}})
}
func (c *eventConsumer) AcknowledgeEvent(ctx context.Context, consumerID, eventID string) (caught error) {
	defer try.Return(&caught)
	op, ok := platform.OperationContextFrom(ctx)
	try.RejectIf(!ok, platform.CodeDependencyUnavailable, false, "事件确认缺少可信上下文")
	key := "event.ack." + platform.HashBytes([]byte(consumerID+":"+eventID))
	op.OperationID = key
	op.RootOperationID = eventID
	raw := try.Value(c.raw.AcknowledgeEvent(platform.WithOperationContext(ctx, op), eventID, struct {
		ConsumerID string `json:"consumerId"`
	}{consumerID}, key))
	var result struct {
		Acknowledged bool `json:"acknowledged"`
	}
	try.RejectIf(c.validateAck(raw) != nil || json.Unmarshal(raw, &result) != nil || !result.Acknowledged, platform.CodeIntegrityError, false, "事件确认回执不符合生产方合同")
	return nil
}

// SchemaSQL inbox表结构；各服务启动时以platform为准建表。
const SchemaSQL = `CREATE TABLE IF NOT EXISTS nw_inbox (
	event_id      TEXT PRIMARY KEY,
	event_type    TEXT NOT NULL,
	event_version INTEGER NOT NULL,
	producer      TEXT NOT NULL,
	subject_id    TEXT NOT NULL,
	revision      INTEGER NOT NULL,
	payload_hash  TEXT NOT NULL,
	state         TEXT NOT NULL DEFAULT 'applied',
	processed_at  TEXT NOT NULL
)`
const schemaIndexSQL = `CREATE INDEX IF NOT EXISTS idx_nw_inbox_stream ON nw_inbox (producer, event_type, event_version, subject_id, state, revision)`

// EnsureSchema 创建inbox表与索引；幂等。
func EnsureSchema(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, SchemaSQL); err != nil {
		return platform.NewError(platform.CodeInternal, true, "创建inbox表失败")
	}
	if _, err := db.ExecContext(ctx, schemaIndexSQL); err != nil {
		return platform.NewError(platform.CodeInternal, true, "创建inbox索引失败")
	}
	return nil
}

const lookupSQL = `SELECT payload_hash, state, event_type, event_version, producer, subject_id, revision FROM nw_inbox WHERE event_id = ?`
const maxRevisionSQL = `SELECT MAX(revision) FROM nw_inbox WHERE producer = ? AND event_type = ? AND event_version = ? AND subject_id = ? AND state = 'applied'`
const insertSQL = `INSERT INTO nw_inbox
	(event_id, event_type, event_version, producer, subject_id, revision, payload_hash, state, processed_at)
VALUES (?, ?, ?, ?, ?, ?, ?, 'applied', ?)`
const quarantineSQL = `UPDATE nw_inbox SET state = 'quarantined' WHERE event_id = ?`

// ClaimInbox 兼容旧事务接口。冲突隔离仅在调用方提交事务后持久；
// 新业务处理应在任何业务写入前调用ClaimInboxBeforeWrite。
func ClaimInbox(tx platform.Tx, envelope platform.EventEnvelope) (bool, error) {
	fresh, _, err := claimInbox(context.Background(), tx, envelope)
	return fresh, err
}

// ClaimInboxBeforeWrite 必须是事务中的首项写操作；commitClaim只能提交此隔离写入。
// 隔离成功先提交再返回原完整性错误，避免通常的错误回滚把隔离标记抹掉。
func ClaimInboxBeforeWrite(ctx context.Context, tx platform.Tx, envelope platform.EventEnvelope, commitClaim func() error) (_ bool, caught error) {
	defer try.Return(&caught)
	try.RejectIf(commitClaim == nil, platform.CodeValidation, false, "缺少事件隔离提交回调")
	fresh, quarantined, err := claimInbox(ctx, tx, envelope)
	if quarantined {
		try.Check(commitClaim())
	}
	return fresh, err
}

func claimInbox(ctx context.Context, tx platform.Tx, envelope platform.EventEnvelope) (_ bool, _ bool, caught error) {
	defer try.Return(&caught)
	try.Check(validateEnvelope(envelope))
	payloadHash := platform.HashBytes(envelope.Payload)
	var existingHash, state, eventType, producer, subject string
	var version, revision int64
	err := tx.QueryRowContext(ctx, lookupSQL, envelope.EventID).Scan(&existingHash, &state, &eventType, &version, &producer, &subject, &revision)
	switch {
	case err == nil:
		try.RejectIf(state == "quarantined", platform.CodeIntegrityError, false, "事件已隔离，不能确认或继续处理")
		try.RejectIf(state != "applied", platform.CodeIntegrityError, false, "事件处理状态损坏")
		if existingHash != payloadHash || eventType != envelope.EventType || version != int64(envelope.EventVersion) || producer != envelope.Producer || subject != envelope.SubjectID || revision != envelope.Revision {
			if _, err := tx.ExecContext(ctx, quarantineSQL, envelope.EventID); err != nil {
				return false, false, platform.NewError(platform.CodeInternal, true, "隔离inbox行失败")
			}
			return false, true, platform.NewError(platform.CodeIntegrityError, false, "同eventId的事件身份或载荷不一致")
		}
		return false, false, nil
	case !errors.Is(err, sql.ErrNoRows):
		return false, false, platform.NewError(platform.CodeInternal, true, "读取inbox失败")
	}
	var maxRevision sql.NullInt64
	try.RejectIf(tx.QueryRowContext(ctx, maxRevisionSQL, envelope.Producer, envelope.EventType, envelope.EventVersion, envelope.SubjectID).Scan(&maxRevision) != nil, platform.CodeInternal, true, "读取inbox修订失败")
	if maxRevision.Valid && envelope.Revision < maxRevision.Int64 {
		return false, false, nil
	}
	if _, err := tx.ExecContext(ctx, insertSQL, envelope.EventID, envelope.EventType, envelope.EventVersion, envelope.Producer, envelope.SubjectID, envelope.Revision, payloadHash, platform.Now()); err != nil {
		// 并发冲突不能未经核对就确认；保留原事件，交由jobs下一次投递读取完整身份。
		try.RejectIf(strings.Contains(err.Error(), "UNIQUE constraint failed"), platform.CodeConflict, true, "事件并发认领尚未确认")
		return false, false, platform.NewError(platform.CodeInternal, true, "写入inbox失败")
	}
	return true, false, nil
}

// validateEnvelope 校验信封字段与载荷；载荷schema由消费方配置校验。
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
