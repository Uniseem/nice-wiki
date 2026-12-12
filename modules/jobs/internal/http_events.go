package internal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/problem"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/jobs/internal/gen"
)

// NewEventHandlers 仅交给统一NewServiceHandler；身份、epoch、schema与路径值已在入口建立。
// 其余业务handler未完成时，不以本组映射冒充完整Application。
func NewEventHandlers() map[string]http.Handler {
	return map[string]http.Handler{
		"publishEvent": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			var input PublishEventInput
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				writeEventResponse(w, op.RequestID, nil, platform.NewError(platform.CodeValidation, false, "事件请求绑定失败"), 0)
				return
			}
			result, err := PublishEvent(r.Context(), op, input)
			writeEventResponse(w, op.RequestID, result, err, http.StatusAccepted)
		}),
		"acknowledgeEvent": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			var body struct {
				ConsumerID string `json:"consumerId"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeEventResponse(w, op.RequestID, nil, platform.NewError(platform.CodeValidation, false, "事件确认请求绑定失败"), 0)
				return
			}
			result, err := AcknowledgeEvent(r.Context(), op, AcknowledgeEventInput{EventID: r.PathValue("eventId"), ConsumerID: body.ConsumerID, DataEpoch: op.DataEpoch})
			writeEventResponse(w, op.RequestID, result, err, http.StatusOK)
		}),
		"replayDelivery": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			result, err := ReplayDelivery(r.Context(), op, ReplayDeliveryInput{DeliveryID: r.PathValue("deliveryId")})
			writeEventResponse(w, op.RequestID, result, err, http.StatusOK)
		}),
		"subscribeEvents": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			result, err := SubscribeEvents(r.Context(), op, SubscribeEventsInput{ConsumerID: r.URL.Query().Get("consumerId"), Mode: r.URL.Query().Get("mode"), LastEventID: r.Header.Get("Last-Event-ID"), DataEpoch: op.DataEpoch})
			if err != nil {
				writeEventResponse(w, op.RequestID, nil, err, 0)
				return
			}
			// 公共pump开始后只可结束流，不能再追加JSON Problem。
			_ = apivalidate.ServeEventStream(r.Context(), w, result.Stream)
		}),
	}
}

func writeEventResponse(w http.ResponseWriter, requestID platform.Identifier, result any, err error, status int) {
	if err != nil {
		_ = problem.WriteProblem(w, problem.FromError(err, requestID))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(result)
}

// NewManagementHandlers 只交统一完整ServiceHandler；不自行验签或重做schema。
func NewManagementHandlers(key platform.SigningKey) map[string]http.Handler {
	return map[string]http.Handler{
		"cancelJob": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			var body struct{}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				writeEventResponse(w, op.RequestID, nil, platform.NewError(platform.CodeValidation, false, "取消请求正文不可读"), 0)
				return
			}
			result, err := RequestCancel(r.Context(), op, RequestCancelInput{
				JobID: r.PathValue("jobId"), Actor: op.Actor, DataEpoch: op.DataEpoch,
			})
			writeEventResponse(w, op.RequestID, result, err, http.StatusOK)
		}),
		"listJobs": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			input := ListJobsInput{Page: ManagementPageRequest{Limit: limit, Cursor: r.URL.Query().Get("cursor")}, State: r.URL.Query().Get("state"), Owner: r.URL.Query().Get("owner")}
			result, err := ListJobs(WithManagementKey(r.Context(), key), op, input)
			writeEventResponse(w, op.RequestID, result, err, http.StatusOK)
		}),
		"listDeliveries": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			input := ListDeliveriesInput{Page: ManagementPageRequest{Limit: limit, Cursor: r.URL.Query().Get("cursor")}, Producer: r.URL.Query().Get("producer")}
			result, err := ListDeliveries(WithManagementKey(r.Context(), key), op, input)
			writeEventResponse(w, op.RequestID, result, err, http.StatusOK)
		}),
		"retryJob": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			op, _ := platform.OperationContextFrom(r.Context())
			var input RetryJobInput
			if json.NewDecoder(r.Body).Decode(&input) != nil || input.JobID != r.PathValue("jobId") {
				writeEventResponse(w, op.RequestID, nil, platform.NewError(platform.CodeValidation, false, "任务重试路径与正文不一致"), 0)
				return
			}
			result, err := RetryJob(r.Context(), op, input)
			writeEventResponse(w, op.RequestID, result, err, http.StatusOK)
		}),
	}
}

type SubscribeEventsInput struct {
	ConsumerID  string
	LastEventID string
	Mode        string
	DataEpoch   platform.Identifier
}
type SubscribeEventsResult struct{ Stream platform.EventStream }

type eventSubscription struct {
	store    *Store
	op       OperationContext
	consumer string
	mu       sync.Mutex
	lastID   string
	closed   bool
	stop     chan struct{}
}

// SubscribeEvents 只建立登记服务的durable增量流；portal原payload广播保持关闭。
func SubscribeEvents(ctx context.Context, op OperationContext, in SubscribeEventsInput) (_ SubscribeEventsResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(in.Mode == "ephemeral", platform.CodeUnsupportedCapability, false, "浏览器事件安全投影尚未开放")
	try.RejectIf(in.Mode != "durable" || in.ConsumerID != op.CallerService || in.ConsumerID == "portal", platform.CodeForbidden, false, "只能订阅本服务登记的durable事件")
	registered := false
	for _, definition := range gen.EventTypes {
		if consumerHasEvent(in.ConsumerID, definition.Name, definition.Version) {
			registered = true
			break
		}
	}
	try.RejectIf(!registered, platform.CodeForbidden, false, "服务未登记任何事件订阅")
	work := try.Value(beginLeaseOperation(ctx, op, in.DataEpoch))
	defer work.close()
	if in.LastEventID != "" {
		cursor, err := strconv.ParseInt(in.LastEventID, 10, 64)
		try.RejectIf(err != nil || cursor < 0, platform.CodeValidation, false, "事件续传游标不合法")
		var latest int64
		try.Map(work.tx.QueryRowContext(ctx, `SELECT last_seq FROM event_sequence WHERE singleton=1`).Scan(&latest), mapQueueDBError)
		try.RejectIf(cursor > latest, platform.CodeNotFound, false, "事件续传水位不存在")
	}
	store := work.store
	store.eventMu.Lock()
	defer store.eventMu.Unlock()
	if store.eventStreams == nil {
		store.eventStreams = make(map[string]int)
	}
	try.RejectIf(store.eventStreams[in.ConsumerID] >= 2, platform.CodeRateLimited, true, "该消费者事件连接已达上限")
	store.eventStreams[in.ConsumerID]++
	return SubscribeEventsResult{Stream: &eventSubscription{store: store, op: op, consumer: in.ConsumerID, lastID: in.LastEventID, stop: make(chan struct{})}}, nil
}

// Next 每次只交付一个事件；没有可见行时不持数据库事务等待。
func (stream *eventSubscription) Next(ctx context.Context) (platform.EventEnvelope, error) {
	for {
		select {
		case <-stream.stop:
			return platform.EventEnvelope{}, io.EOF
		default:
		}
		event, seq, found, err := stream.nextDelivery(ctx)
		if err != nil {
			_ = stream.Close()
			return platform.EventEnvelope{}, err
		}
		if found {
			stream.mu.Lock()
			if stream.closed {
				stream.mu.Unlock()
				return platform.EventEnvelope{}, io.EOF
			}
			stream.lastID = strconv.FormatInt(seq, 10)
			stream.mu.Unlock()
			return event, nil
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			_ = stream.Close()
			return platform.EventEnvelope{}, ctx.Err()
		case <-stream.stop:
			timer.Stop()
			return platform.EventEnvelope{}, io.EOF
		case <-timer.C:
		}
	}
}

func (stream *eventSubscription) LastID() string {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	return stream.lastID
}

func (stream *eventSubscription) Close() error {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if stream.closed {
		return nil
	}
	stream.closed = true
	close(stream.stop)
	stream.store.eventMu.Lock()
	stream.store.eventStreams[stream.consumer]--
	stream.store.eventMu.Unlock()
	return nil
}

func (stream *eventSubscription) nextDelivery(ctx context.Context) (_ platform.EventEnvelope, _ int64, _ bool, caught error) {
	defer try.Return(&caught)
	work, err := beginLeaseOperation(ctx, stream.op, stream.op.DataEpoch)
	try.Check(err)
	defer work.close()
	var id, eventID, retryAt string
	var revision int64
	err = work.tx.QueryRowContext(ctx, `SELECT d.delivery_id,d.event_id,d.revision,d.retry_at FROM deliveries d JOIN events e ON e.event_id=d.event_id
		WHERE d.consumer_id=? AND d.state='queued' AND e.data_epoch=? AND julianday(d.retry_at)<=julianday(?)
		AND NOT EXISTS(SELECT 1 FROM deliveries prior JOIN events previous ON previous.event_id=prior.event_id
			WHERE prior.consumer_id=d.consumer_id AND previous.data_epoch=e.data_epoch AND previous.producer=e.producer
			AND previous.subject_id=e.subject_id AND previous.event_seq<e.event_seq AND prior.state<>'acknowledged')
		ORDER BY e.event_seq LIMIT 1`, stream.consumer, stream.op.DataEpoch, work.now.Format(time.RFC3339Nano)).Scan(&id, &eventID, &revision, &retryAt)
	if errors.Is(err, sql.ErrNoRows) {
		return platform.EventEnvelope{}, 0, false, nil
	}
	try.Map(err, mapQueueDBError)
	visibleAt, err := time.Parse(time.RFC3339Nano, retryAt)
	try.RejectIf(err != nil, platform.CodeIntegrityError, false, "事件可见时间损坏")
	if visibleAt.After(work.now) {
		return platform.EventEnvelope{}, 0, false, nil
	}
	record, err := work.readEventRecord(ctx, eventID)
	try.Check(err)
	try.RejectIf(!consumerHasEvent(stream.consumer, record.envelope.EventType, record.envelope.EventVersion), platform.CodeForbidden, false, "持久投递不在消费者登记范围")
	updated, err := work.tx.ExecContext(ctx, `UPDATE deliveries SET state='delivering',lease_expires_at=?,revision=revision+1
		WHERE delivery_id=? AND consumer_id=? AND state='queued' AND revision=?`, work.now.Add(30*time.Second).Format(time.RFC3339Nano), id, stream.consumer, revision)
	try.Map(err, mapQueueDBError)
	if n, err := updated.RowsAffected(); err != nil || n != 1 {
		return platform.EventEnvelope{}, 0, false, platform.NewError(platform.CodeConflict, false, "事件投递已被其他连接领取")
	}
	try.Map(work.tx.Commit(), mapQueueDBError)
	return record.envelope, record.seq, true, nil
}
