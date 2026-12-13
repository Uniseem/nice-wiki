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

// 统一入口已校验服务身份、代次和结构。流式响应另行处理。
func jobResponse(status int, run apivalidate.Operation) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		op, _ := platform.OperationContextFrom(r.Context())
		result, err := run(r, op)
		writeEventResponse(w, op.RequestID, result, err, status)
	})
}

func jobBody[I any](status int, invalid string, run func(*http.Request, platform.OperationContext, I) (any, error)) http.Handler {
	return jobResponse(status, func(r *http.Request, op platform.OperationContext) (any, error) {
		var input I
		if json.NewDecoder(r.Body).Decode(&input) != nil {
			return nil, platform.NewError(platform.CodeValidation, false, "%s", invalid)
		}
		return run(r, op, input)
	})
}

func NewEventHandlers() map[string]http.Handler {
	return map[string]http.Handler{
		"publishEvent": jobResponse(http.StatusAccepted, apivalidate.Body(PublishEvent, "事件请求绑定失败", nil)),
		"acknowledgeEvent": jobBody(http.StatusOK, "事件确认请求绑定失败", func(r *http.Request, op platform.OperationContext, body struct {
			ConsumerID string `json:"consumerId"`
		}) (any, error) {
			return AcknowledgeEvent(r.Context(), op, AcknowledgeEventInput{EventID: r.PathValue("eventId"), ConsumerID: body.ConsumerID, DataEpoch: op.DataEpoch})
		}),
		"replayDelivery": jobResponse(http.StatusOK, func(r *http.Request, op platform.OperationContext) (any, error) {
			return ReplayDelivery(r.Context(), op, ReplayDeliveryInput{DeliveryID: r.PathValue("deliveryId")})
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
		"cancelJob": jobBody(http.StatusOK, "取消请求正文不可读", func(r *http.Request, op platform.OperationContext, body struct{}) (any, error) {
			return RequestCancel(r.Context(), op, RequestCancelInput{
				JobID: r.PathValue("jobId"), Actor: op.Actor, DataEpoch: op.DataEpoch,
			})
		}),
		"listJobs": jobResponse(http.StatusOK, func(r *http.Request, op platform.OperationContext) (any, error) {
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			input := ListJobsInput{Page: ManagementPageRequest{Limit: limit, Cursor: r.URL.Query().Get("cursor")}, State: r.URL.Query().Get("state"), Owner: r.URL.Query().Get("owner")}
			return ListJobs(WithManagementKey(r.Context(), key), op, input)
		}),
		"listDeliveries": jobResponse(http.StatusOK, func(r *http.Request, op platform.OperationContext) (any, error) {
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			input := ListDeliveriesInput{Page: ManagementPageRequest{Limit: limit, Cursor: r.URL.Query().Get("cursor")}, Producer: r.URL.Query().Get("producer")}
			return ListDeliveries(WithManagementKey(r.Context(), key), op, input)
		}),
		"retryJob": jobResponse(http.StatusOK, apivalidate.Body(RetryJob, "任务重试路径与正文不一致",
			apivalidate.MatchPath("jobId", "任务重试路径与正文不一致", func(in *RetryJobInput) string { return in.JobID }))),
	}
}

type SubscribeEventsInput struct {
	ConsumerID, LastEventID string
	Mode                    string
	DataEpoch               platform.Identifier
}
type SubscribeEventsResult struct{ Stream platform.EventStream }

type eventSubscription struct {
	store    *Store
	op       platform.OperationContext
	consumer string
	mu       sync.Mutex
	lastID   string
	closed   bool
	stop     chan struct{}
}

// SubscribeEvents 只建立登记服务的durable增量流；portal原payload广播保持关闭。
func SubscribeEvents(ctx context.Context, op platform.OperationContext, in SubscribeEventsInput) (_ SubscribeEventsResult, caught error) {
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
	work := try.Value(beginLeaseOperation(ctx, stream.op, stream.op.DataEpoch))
	defer work.close()
	var id, eventID, retryAt string
	var revision int64
	err := work.tx.QueryRowContext(ctx, `SELECT d.delivery_id,d.event_id,d.revision,d.retry_at FROM deliveries d JOIN events e ON e.event_id=d.event_id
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
	record := try.Value(work.readEventRecord(ctx, eventID))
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
