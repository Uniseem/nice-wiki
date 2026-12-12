package internal

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/jobs/internal/gen"
)

type PublishEventInput struct{ Event platform.EventEnvelope }
type PublishEventResult = gen.PublishEventResult

type eventRecord struct {
	envelope platform.EventEnvelope
	seq      int64
	hash     string
}

// PublishEvent 只在完整信封、全部consumer投递与回执durable后确认生产方outbox。
func PublishEvent(ctx context.Context, op OperationContext, in PublishEventInput) (_ PublishEventResult, caught error) {
	defer try.Return(&caught)
	if _, err := ValidateEnvelope(ctx, op, ValidateEnvelopeInput{Event: in.Event}); err != nil {
		return PublishEventResult{}, err
	}
	work := try.Value(beginLeaseOperation(ctx, op, in.Event.DataEpoch))
	defer work.close()
	encoded, hash := encodeEvent(in.Event)
	var result PublishEventResult
	found := try.Value(work.eventReceipt(ctx, op, "publish", encoded, &result))
	if found {
		return result, nil
	}
	prior, err := work.readEventRecord(ctx, in.Event.EventID)
	if err == nil {
		try.RejectIf(prior.hash != hash, platform.CodeConflict, false, "事件ID已绑定不同信封")
		result = PublishEventResult{Accepted: true, EventId: in.Event.EventID}
	} else {
		var problem *platform.Error
		if !errors.As(err, &problem) || problem.Code != platform.CodeNotFound {
			return PublishEventResult{}, err
		}
		var seq int64
		try.Map(work.tx.QueryRowContext(ctx, `UPDATE event_sequence SET last_seq=last_seq+1 WHERE singleton=1 RETURNING last_seq`).Scan(&seq), mapQueueDBError)
		if _, err := work.tx.ExecContext(ctx, `INSERT INTO events(event_id,event_seq,envelope_json,source_revision,data_epoch,producer,event_type,event_version,subject_id,envelope_hash)
			VALUES(?,?,?,?,?,?,?,?,?,?)`, in.Event.EventID, seq, encoded, in.Event.Revision, in.Event.DataEpoch,
			in.Event.Producer, in.Event.EventType, in.Event.EventVersion, in.Event.SubjectID, hash); err != nil {
			return PublishEventResult{}, mapQueueDBError(err)
		}
		definition, _ := findEventDefinition(in.Event.EventType, in.Event.EventVersion)
		for _, consumer := range definition.Consumers {
			if _, err := work.tx.ExecContext(ctx, `INSERT INTO deliveries(event_id,consumer_id,state,attempt,retry_at,delivery_id)
				VALUES(?,?,'queued',0,?,?)`, in.Event.EventID, consumer, work.now.Format(time.RFC3339Nano), platform.NewIdentifier()); err != nil {
				return PublishEventResult{}, mapQueueDBError(err)
			}
		}
		result = PublishEventResult{Accepted: true, EventId: in.Event.EventID}
	}
	try.Check(work.saveEventReceipt(ctx, op, "publish", encoded, result))
	try.Map(work.tx.Commit(), mapQueueDBError)
	return result, nil
}

func encodeEvent(event platform.EventEnvelope) ([]byte, platform.Hash) {
	var payload any
	decoder := json.NewDecoder(bytes.NewReader(event.Payload))
	decoder.UseNumber()
	_ = decoder.Decode(&payload)
	event.Payload, _ = json.Marshal(payload)
	encoded, _ := json.Marshal(event)
	return encoded, platform.HashBytes(encoded)
}

func (work *leaseOperation) readEventRecord(ctx context.Context, eventID string) (_ eventRecord, caught error) {
	defer try.Return(&caught)
	var record eventRecord
	var encoded []byte
	var epoch, producer, name, subject string
	var version int
	var revision int64
	err := work.tx.QueryRowContext(ctx, `SELECT event_seq,envelope_json,envelope_hash,data_epoch,producer,event_type,event_version,subject_id,source_revision FROM events WHERE event_id=?`, eventID).
		Scan(&record.seq, &encoded, &record.hash, &epoch, &producer, &name, &version, &subject, &revision)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "事件不存在")
	try.Map(err, mapQueueDBError)
	if epoch != work.runtime.DataEpoch {
		return eventRecord{}, epochMismatch()
	}
	try.RejectIf(json.Unmarshal(encoded, &record.envelope) != nil, platform.CodeIntegrityError, false, "持久事件信封损坏")
	event := record.envelope
	try.RejectIf(event.EventID != eventID || event.DataEpoch != epoch || event.Producer != producer || event.EventType != name || event.EventVersion != version || event.SubjectID != subject || event.Revision != revision, platform.CodeIntegrityError, false, "事件信封与索引不一致")
	if record.hash == "" {
		definition, err := findEventDefinition(name, version)
		try.RejectIf(err != nil, platform.CodeIntegrityError, false, "旧事件规格未登记")
		try.RejectIf(definition.Producer != event.Producer || !platform.ValidIdentifier(event.EventID) || !platform.ValidIdentifier(event.SubjectID) || !platform.ValidIdentifier(event.DataEpoch) || event.Revision < 0, platform.CodeIntegrityError, false, "旧事件生产方或信封标识不满足登记约束")
		if _, err := platform.ParseTimestamp(event.OccurredAt); err != nil {
			return eventRecord{}, platform.NewError(platform.CodeIntegrityError, false, "旧事件发生时间不合法")
		}
		try.RejectIf(validateEventPayload(definition, event.Payload) != nil, platform.CodeIntegrityError, false, "旧事件载荷不满足当前版本规格")
		_, record.hash = encodeEvent(event)
	} else if platform.HashBytes(encoded) != record.hash {
		return eventRecord{}, platform.NewError(platform.CodeIntegrityError, false, "事件信封哈希不一致")
	}
	return record, nil
}

func (work *leaseOperation) eventReceipt(ctx context.Context, op OperationContext, kind string, request []byte, result any) (_ bool, caught error) {
	defer try.Return(&caught)
	var hash string
	var encoded []byte
	err := work.tx.QueryRowContext(ctx, `SELECT request_hash,result_json FROM event_operations WHERE caller=? AND data_epoch=? AND operation_kind=? AND operation_id=?`, op.CallerService, op.DataEpoch, kind, op.OperationID).Scan(&hash, &encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	try.Map(err, mapQueueDBError)
	try.RejectIf(hash != platform.HashBytes(request), platform.CodeConflict, false, "事件操作键已绑定不同输入")
	try.RejectIf(json.Unmarshal(encoded, result) != nil, platform.CodeIntegrityError, false, "事件操作回执损坏")
	return true, nil
}

func (work *leaseOperation) saveEventReceipt(ctx context.Context, op OperationContext, kind string, request []byte, result any) error {
	encoded, err := json.Marshal(result)
	if err != nil {
		return platform.NewError(platform.CodeInternal, false, "事件操作回执编码失败")
	}
	_, err = work.tx.ExecContext(ctx, `INSERT INTO event_operations(caller,data_epoch,operation_kind,operation_id,request_hash,result_json,created_at) VALUES(?,?,?,?,?,?,?)`,
		op.CallerService, op.DataEpoch, kind, op.OperationID, platform.HashBytes(request), encoded, work.now.Format(time.RFC3339Nano))
	return mapQueueDBError(err)
}

// EventPublisher 由生成的self JobsClient经platform适配，不补无关JobsClient假方法。
type EventPublisher = platform.EventPublisher

// RelayOutbox 只装配本域库与运行权威，领取、重试和隔离由platform统一执行。
func RelayOutbox(ctx context.Context, op OperationContext, client EventPublisher) (caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "jobs", platform.CodeForbidden, false, "仅jobs生命周期可以启动本域事件转发")
	try.RejectIf(client == nil, platform.CodeDependencyUnavailable, true, "jobs自指事件发布客户端尚未装配")
	store := currentStore()
	try.RejectIf(store == nil, platform.CodeDependencyUnavailable, true, "任务存储尚未装配")
	store.mu.RLock()
	if store.closed || store.admission == nil {
		store.mu.RUnlock()
		return platform.NewError(platform.CodeDependencyUnavailable, true, "任务后台业务scope尚未装配")
	}
	db, admission := store.db, store.admission
	store.mu.RUnlock()
	return outbox.RunRelay(platform.WithOperationContext(ctx, op), outbox.NewStore(db), client, platform.RelayConfig{
		BatchLimit: 100, PollMillis: 1000, AdmitBatch: admission.AdmitBusiness, BindEventScope: admission.BindOutboxEventScope,
		Runtime: admission.WriteRuntime,
	})
}

type EventDefinition = gen.EventTypeEntry

type ValidateEnvelopeInput struct{ Event platform.EventEnvelope }
type ValidateEnvelopeResult struct{ Valid bool }

type payloadSchema struct {
	once     sync.Once
	validate func(json.RawMessage) error
	err      error
}

var eventPayloadSchemas sync.Map

// ValidateEnvelope 只接受目录固定的生产者与版本，载荷校验机制统一在platform。
func ValidateEnvelope(ctx context.Context, op OperationContext, in ValidateEnvelopeInput) (_ ValidateEnvelopeResult, caught error) {
	defer try.Return(&caught)
	definition := try.Value(findEventDefinition(in.Event.EventType, in.Event.EventVersion))
	try.RejectIf(definition.Producer != in.Event.Producer || op.CallerService != definition.Producer, platform.CodeForbidden, false, "事件生产方与服务身份不符")
	if in.Event.DataEpoch != op.DataEpoch {
		return ValidateEnvelopeResult{}, epochMismatch()
	}
	try.Check(validateEventPayload(definition, in.Event.Payload))
	return ValidateEnvelopeResult{Valid: true}, nil
}

func findEventDefinition(name string, version int) (EventDefinition, error) {
	for _, definition := range gen.EventTypes {
		if definition.Name == name && definition.Version == version {
			return definition, nil
		}
	}
	return EventDefinition{}, platform.NewError(platform.CodeValidation, false, "事件类型或版本未登记")
}

func validateEventPayload(definition EventDefinition, payload []byte) error {
	key := definition.Name + "@" + strconv.Itoa(definition.Version)
	loaded, _ := eventPayloadSchemas.LoadOrStore(key, &payloadSchema{})
	schema := loaded.(*payloadSchema)
	schema.once.Do(func() {
		schema.validate, schema.err = apivalidate.NewPayloadValidator(definition.Document, definition.SchemaName)
	})
	if schema.err != nil {
		return schema.err
	}
	return schema.validate(payload)
}

func consumerHasEvent(consumer string, name string, version int) bool {
	for _, definition := range gen.EventTypes {
		if definition.Name != name || definition.Version != version {
			continue
		}
		for _, registered := range definition.Consumers {
			if registered == consumer {
				return true
			}
		}
	}
	return false
}

type AcknowledgeEventInput struct {
	EventID    string              `json:"eventId"`
	ConsumerID string              `json:"consumerId"`
	DataEpoch  platform.Identifier `json:"dataEpoch"`
}
type AcknowledgeEventResult = gen.AcknowledgeEventResult

type ReplayDeliveryInput struct {
	DeliveryID string `json:"deliveryId"`
}
type ReplayDeliveryResult = gen.ReplayDeliveryResult

type RequeueExpiredDeliveriesInput struct {
	Limit     int
	DataEpoch platform.Identifier
}
type RequeueExpiredDeliveriesResult struct {
	Requeued     int64
	DeadLettered int64
}

type deliveryRecord struct {
	id             string
	eventID        string
	consumer       string
	epoch          string
	producer       string
	name           string
	version        int
	state          string
	attempt        int64
	revision       int64
	seq            int64
	leaseExpiresAt sql.NullString
}

func (work *leaseOperation) readDeliveryRecord(ctx context.Context, deliveryID string, eventID string, consumer string) (_ deliveryRecord, caught error) {
	defer try.Return(&caught)
	var delivery deliveryRecord
	err := work.tx.QueryRowContext(ctx, `SELECT d.delivery_id,d.event_id,d.consumer_id,d.state,d.attempt,d.revision,d.lease_expires_at,
		e.data_epoch,e.producer,e.event_type,e.event_version,e.event_seq FROM deliveries d JOIN events e ON e.event_id=d.event_id
		WHERE (?<>'' AND d.delivery_id=?) OR (?='' AND d.event_id=? AND d.consumer_id=?)`, deliveryID, deliveryID, deliveryID, eventID, consumer).
		Scan(&delivery.id, &delivery.eventID, &delivery.consumer, &delivery.state, &delivery.attempt, &delivery.revision, &delivery.leaseExpiresAt,
			&delivery.epoch, &delivery.producer, &delivery.name, &delivery.version, &delivery.seq)
	try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "事件投递不存在")
	try.Map(err, mapQueueDBError)
	if delivery.epoch != work.runtime.DataEpoch {
		return deliveryRecord{}, epochMismatch()
	}
	return delivery, nil
}

// AcknowledgeEvent 的确认只覆盖本consumer；不把传输游标当已提交业务水位。
func AcknowledgeEvent(ctx context.Context, op OperationContext, in AcknowledgeEventInput) (_ AcknowledgeEventResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != in.ConsumerID, platform.CodeForbidden, false, "只能确认本服务的事件投递")
	work := try.Value(beginLeaseOperation(ctx, op, in.DataEpoch))
	defer work.close()
	delivery := try.Value(work.readDeliveryRecord(ctx, "", in.EventID, in.ConsumerID))
	try.RejectIf(!consumerHasEvent(in.ConsumerID, delivery.name, delivery.version), platform.CodeForbidden, false, "消费者未登记该事件版本")
	request, _ := json.Marshal(in)
	var result AcknowledgeEventResult
	found := try.Value(work.eventReceipt(ctx, op, "ack", request, &result))
	if found {
		return result, nil
	}
	if delivery.state != "acknowledged" {
		try.RejectIf((delivery.state != "delivering" && delivery.state != "queued") || !delivery.leaseExpiresAt.Valid, platform.CodeStaleResult, false, "投递尚未发出或已进入死信")
		updated, err := work.tx.ExecContext(ctx, `UPDATE deliveries SET state='acknowledged',revision=revision+1,last_error_code=''
			WHERE delivery_id=? AND state=? AND revision=?`, delivery.id, delivery.state, delivery.revision)
		try.Map(err, mapQueueDBError)
		if n, err := updated.RowsAffected(); err != nil || n != 1 {
			return AcknowledgeEventResult{}, platform.NewError(platform.CodeConflict, false, "投递状态已变化")
		}
		try.Check(work.advanceConsumerOffset(ctx, in.ConsumerID, in.DataEpoch))
	}
	result = AcknowledgeEventResult{Acknowledged: true}
	try.Check(work.saveEventReceipt(ctx, op, "ack", request, result))
	try.Map(work.tx.Commit(), mapQueueDBError)
	return result, nil
}

func (work *leaseOperation) advanceConsumerOffset(ctx context.Context, consumer string, epoch platform.Identifier) error {
	var watermark int64
	err := work.tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT MIN(e.event_seq)-1 FROM deliveries d JOIN events e ON e.event_id=d.event_id
		WHERE d.consumer_id=? AND e.data_epoch=? AND d.state<>'acknowledged'),(SELECT last_seq FROM event_sequence WHERE singleton=1))`, consumer, epoch).Scan(&watermark)
	if err != nil {
		return mapQueueDBError(err)
	}
	_, err = work.tx.ExecContext(ctx, `INSERT INTO consumer_offsets(consumer_id,data_epoch,acknowledged_seq) VALUES(?,?,?)
		ON CONFLICT(consumer_id,data_epoch) DO UPDATE SET acknowledged_seq=MAX(consumer_offsets.acknowledged_seq,excluded.acknowledged_seq)`, consumer, epoch, watermark)
	return mapQueueDBError(err)
}

// RequeueExpiredDeliveries 不阻塞其他consumer；同一投递到期只计数一次。
func RequeueExpiredDeliveries(ctx context.Context, op OperationContext, in RequeueExpiredDeliveriesInput) (_ RequeueExpiredDeliveriesResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "jobs", platform.CodeForbidden, false, "仅jobs后台可以回收事件确认租约")
	work := try.Value(beginLeaseOperation(ctx, op, in.DataEpoch))
	defer work.close()
	rows, err := work.tx.QueryContext(ctx, `SELECT d.delivery_id,d.attempt,d.revision,d.lease_expires_at FROM deliveries d JOIN events e ON e.event_id=d.event_id
		WHERE e.data_epoch=? AND d.state='delivering' AND (d.lease_expires_at IS NULL OR julianday(d.lease_expires_at)<=julianday(?))
		ORDER BY julianday(d.lease_expires_at),e.event_seq,d.consumer_id LIMIT ?`, in.DataEpoch, work.now.Format(time.RFC3339Nano), in.Limit)
	try.Map(err, mapQueueDBError)
	expired := []deliveryRecord{}
	for rows.Next() {
		var delivery deliveryRecord
		if err := rows.Scan(&delivery.id, &delivery.attempt, &delivery.revision, &delivery.leaseExpiresAt); err != nil {
			_ = rows.Close()
			return RequeueExpiredDeliveriesResult{}, mapQueueDBError(err)
		}
		if !delivery.leaseExpiresAt.Valid {
			_ = rows.Close()
			return RequeueExpiredDeliveriesResult{}, platform.NewError(platform.CodeIntegrityError, false, "活动事件投递缺少确认租约")
		}
		expires, err := time.Parse(time.RFC3339Nano, delivery.leaseExpiresAt.String)
		if err != nil {
			_ = rows.Close()
			return RequeueExpiredDeliveriesResult{}, platform.NewError(platform.CodeIntegrityError, false, "事件确认租约截止损坏")
		}
		if !expires.After(work.now) {
			expired = append(expired, delivery)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return RequeueExpiredDeliveriesResult{}, mapQueueDBError(err)
	}
	_ = rows.Close()
	result := RequeueExpiredDeliveriesResult{}
	for _, delivery := range expired {
		attempt := delivery.attempt + 1
		state := "queued"
		delay := min(time.Second<<uint(min(attempt-1, 9)), 300*time.Second)
		if attempt > 10 {
			state = "dead-letter"
			result.DeadLettered++
		} else {
			result.Requeued++
		}
		updated, err := work.tx.ExecContext(ctx, `UPDATE deliveries SET state=?,attempt=?,retry_at=?,last_error_code=?,revision=revision+1
			WHERE delivery_id=? AND state='delivering' AND attempt=? AND revision=? AND lease_expires_at=?`,
			state, attempt, work.now.Add(delay).Format(time.RFC3339Nano), platform.CodeDeadlineExceeded, delivery.id, delivery.attempt, delivery.revision, delivery.leaseExpiresAt.String)
		try.Map(err, mapQueueDBError)
		if n, err := updated.RowsAffected(); err != nil || n != 1 {
			return RequeueExpiredDeliveriesResult{}, platform.NewError(platform.CodeConflict, false, "事件确认租约已变化")
		}
	}
	try.Map(work.tx.Commit(), mapQueueDBError)
	return result, nil
}

func authorizeDeliveryManagement(ctx context.Context, op OperationContext, deliveryID string) (_ deliveryRecord, caught error) {
	defer try.Return(&caught)
	work := try.Value(beginLeaseOperation(ctx, op, op.DataEpoch))
	delivery, err := work.readDeliveryRecord(ctx, deliveryID, "", "")
	client := work.store.identity
	work.close()
	try.Check(err)
	try.RejectIf(client == nil, platform.CodeDependencyUnavailable, true, "事件重放授权尚未装配")
	definition, err := findEventDefinition(delivery.name, delivery.version)
	try.RejectIf(err != nil || definition.Producer != delivery.producer || definition.ManagementPermission == "", platform.CodeIntegrityError, false, "持久事件缺少登记生产方或管理权限")
	try.RejectIf(!consumerHasEvent(delivery.consumer, delivery.name, delivery.version), platform.CodeForbidden, false, "消费者未登记该事件版本")
	try.Check(authorizePermission(ctx, op, client, definition.ManagementPermission, delivery.id))
	return delivery, nil
}

// ReplayDelivery 只重排原死信，不能覆盖已确认或正在处理的投递。
func ReplayDelivery(ctx context.Context, op OperationContext, in ReplayDeliveryInput) (_ ReplayDeliveryResult, caught error) {
	defer try.Return(&caught)
	authorized := try.Value(authorizeDeliveryManagement(ctx, op, in.DeliveryID))
	work := try.Value(beginLeaseOperation(ctx, op, op.DataEpoch))
	defer work.close()
	delivery := try.Value(work.readDeliveryRecord(ctx, in.DeliveryID, "", ""))
	try.RejectIf(delivery.eventID != authorized.eventID || delivery.consumer != authorized.consumer || delivery.epoch != authorized.epoch || delivery.producer != authorized.producer || delivery.name != authorized.name || delivery.version != authorized.version, platform.CodeConflict, false, "投递授权作用域已变化")
	request, _ := json.Marshal(struct {
		DeliveryID string `json:"deliveryId"`
		Actor      string `json:"actor"`
		Site       string `json:"site"`
	}{in.DeliveryID, op.Actor.SubjectID, op.Actor.SiteID})
	var result ReplayDeliveryResult
	found := try.Value(work.eventReceipt(ctx, op, "replay", request, &result))
	if found {
		return result, nil
	}
	try.RejectIf(delivery.state != "dead-letter", platform.CodeConflict, false, "只能重放死信投递")
	updated, err := work.tx.ExecContext(ctx, `UPDATE deliveries SET state='queued',attempt=0,retry_at=?,lease_expires_at=NULL,last_error_code='',revision=revision+1
		WHERE delivery_id=? AND state='dead-letter' AND revision=?`, work.now.Format(time.RFC3339Nano), delivery.id, delivery.revision)
	try.Map(err, mapQueueDBError)
	if n, err := updated.RowsAffected(); err != nil || n != 1 {
		return ReplayDeliveryResult{}, platform.NewError(platform.CodeConflict, false, "死信投递已变化")
	}
	result = ReplayDeliveryResult{Queued: true}
	try.Check(work.saveEventReceipt(ctx, op, "replay", request, result))
	try.Map(work.tx.Commit(), mapQueueDBError)
	return result, nil
}
