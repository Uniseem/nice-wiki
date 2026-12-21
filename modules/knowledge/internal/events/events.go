package events

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/inbox"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/knowledge/internal/gen"
	indexer "nice-wiki/modules/knowledge/internal/index"
	"nice-wiki/modules/knowledge/internal/overview"
	"nice-wiki/modules/knowledge/internal/tree"
)

type ConsumeEventsInput struct {
	ConsumerID  string `json:"consumerId"`
	MaxInFlight int    `json:"maxInFlight"`
}
type ConsumeEventsResult = platform.ConsumerRunResult

// ConsumeEvents 只装配本域登记的原信封处理函数；订阅、代次、确认和统计由平台拥有。
func ConsumeEvents(ctx context.Context, op platform.OperationContext, input ConsumeEventsInput) (_ ConsumeEventsResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "knowledge" || op.Actor.Kind != "service" || input.ConsumerID != "knowledge", platform.CodeForbidden, false, "仅本域后台可订阅索引事件")
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	try.RejectIf(runtime.Jobs == nil || runtime.WriteWindow == nil || runtime.Validators["JobsAcknowledgeEventResult"] == nil || runtime.Validators["PublicationChangedPayload"] == nil || runtime.Validators["PublicationWithdrawnPayload"] == nil, platform.CodeDependencyUnavailable, false, "索引事件订阅依赖未装配")
	client := try.Value(inbox.NewEventConsumer(runtime.Jobs, runtime.Validators["JobsAcknowledgeEventResult"]))
	validate := func(eventType string, version int, payload json.RawMessage) error {
		if version != 1 {
			return platform.NewError(platform.CodeValidation, false, "索引事件版本未登记")
		}
		switch eventType {
		case "content.publication.changed":
			return runtime.Validators["PublicationChangedPayload"](payload)
		case "content.publication.withdrawn":
			return runtime.Validators["PublicationWithdrawnPayload"](payload)
		}
		return platform.NewError(platform.CodeValidation, false, "索引事件类型未登记")
	}
	handlers := platform.EventHandlerRegistry{
		"content.publication.changed": func(work context.Context, delivery platform.EventDelivery) error {
			current, _ := platform.OperationContextFrom(work)
			var payload struct {
				Reference gen.PublishedRevisionRef `json:"reference"`
			}
			if json.Unmarshal(delivery.Envelope.Payload, &payload) != nil {
				return platform.NewError(platform.CodeValidation, false, "发布事件绑定失败")
			}
			_, err := HandlePublication(work, current, HandlePublicationInput{EventID: delivery.Envelope.EventID, Document: payload.Reference, Event: delivery.Envelope})
			return err
		},
		"content.publication.withdrawn": func(work context.Context, delivery platform.EventDelivery) (caught error) {
			defer try.Return(&caught)
			current, _ := platform.OperationContextFrom(work)
			var payload struct {
				DocumentID         string `json:"documentId"`
				VisibilityRevision int    `json:"visibilityRevision"`
			}
			try.RejectIf(json.Unmarshal(delivery.Envelope.Payload, &payload) != nil, platform.CodeValidation, false, "撤回事件绑定失败")
			result := try.Value(HandleWithdrawal(work, current, HandleWithdrawalInput{DocumentID: payload.DocumentID, VisibilityRevision: payload.VisibilityRevision, Event: delivery.Envelope}))
			if !result.Removed {
				return inbox.ErrEventSkipped
			}
			return nil
		},
	}
	config := platform.ConsumerConfig{ConsumerID: "knowledge", SiteID: op.Actor.SiteID, Events: []string{"content.publication.changed@1", "content.publication.withdrawn@1"}, MaxInFlight: input.MaxInFlight, ValidatePayload: validate, Runtime: runtime.WriteWindow}
	return inbox.RunConsumerWithResult(ctx, client, config, handlers)
}

type PublishOutboxInput struct {
	Limit    int    `json:"limit"`
	WorkerID string `json:"workerId"`
}
type PublishOutboxResult struct {
	Published int64 `json:"published"`
	Pending   int64 `json:"pending"`
}

// PublishOutbox 复用平台单批relay，pending只代表本批未确认数，不假报全域积压。
func PublishOutbox(ctx context.Context, op platform.OperationContext, input PublishOutboxInput) (_ PublishOutboxResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "knowledge" || op.Actor.Kind != "service", platform.CodeForbidden, false, "仅本域后台可转发索引事件")
	runtime := try.Value(indexer.RuntimeFromContext(ctx))
	try.RejectIf(runtime.Jobs == nil || runtime.WriteWindow == nil, platform.CodeDependencyUnavailable, false, "索引事件转发依赖未装配")
	config := platform.RelayConfig{BatchLimit: input.Limit, PollMillis: 1000, Runtime: func(work context.Context) (_ platform.RuntimeView, caught error) {
		defer try.Return(&caught)
		view := try.Value(runtime.WriteWindow(work))
		try.RejectIf(view.DataEpoch != op.DataEpoch, platform.CodeStaleResult, false, "索引事件打开代次已改变")
		return view, nil
	}}
	result := try.Value(outbox.RunRelayBatch(platform.WithOperationContext(ctx, op), outbox.NewStore(runtime.DB), outbox.NewEventPublisher(runtime.Jobs), config))
	return PublishOutboxResult{Published: result.Relayed, Pending: result.Pending}, nil
}

type HandlePublicationInput struct {
	EventID  string                   `json:"eventId"`
	Document gen.PublishedRevisionRef `json:"document"`
	Event    platform.EventEnvelope   `json:"event"`
}
type HandlePublicationResult struct {
	Accepted bool `json:"accepted"`
}

// HandlePublication 把发布的文档标为待建章节树，并请求重算全站概括；建树由后台循环完成。
func HandlePublication(ctx context.Context, op platform.OperationContext, input HandlePublicationInput) (_ HandlePublicationResult, caught error) {
	defer try.Return(&caught)
	var payload struct {
		SiteID             string                   `json:"siteId"`
		Reference          gen.PublishedRevisionRef `json:"reference"`
		VisibilityRevision int                      `json:"visibilityRevision"`
	}
	try.RejectIf(json.Unmarshal(input.Event.Payload, &payload) != nil || input.EventID != input.Event.EventID || input.Event.EventType != "content.publication.changed" || payload.SiteID != op.Actor.SiteID || payload.Reference != input.Document || input.Document.DocumentId != input.Event.SubjectID || input.Document.DataEpoch != op.DataEpoch || int64(payload.VisibilityRevision) != input.Event.Revision, platform.CodeValidation, false, "发布事件引用或水位不一致")
	work, tx, cancel := try.Triple(indexer.BeginWrite(ctx, op))
	defer cancel()
	defer tx.Rollback()
	result := HandlePublicationResult{Accepted: true}
	if !try.Value(indexer.ConsumeInbox(work, op, input.Event, tx)) {
		return result, nil
	}
	if !try.Value(advanceWatermark(work, tx, op, input.Document.DocumentId, payload.VisibilityRevision, false)) {
		try.IO(tx.Commit(), platform.CodeInternal, false, "旧发布事件消费提交失败")
		return result, nil
	}
	try.Check(tree.MarkPending(work, tx, op, input.Document))
	try.Check(overview.RequestRefresh(work, tx, op))
	try.IO(tx.Commit(), platform.CodeInternal, false, "发布事件消费提交失败")
	return result, nil
}

type HandleWithdrawalInput struct {
	DocumentID         string                 `json:"documentId"`
	VisibilityRevision int                    `json:"visibilityRevision"`
	Event              platform.EventEnvelope `json:"event"`
}
type HandleWithdrawalResult struct {
	Removed bool `json:"removed"`
}

// HandleWithdrawal 删掉撤回文档的章节树，并请求重算全站概括。
func HandleWithdrawal(ctx context.Context, op platform.OperationContext, input HandleWithdrawalInput) (_ HandleWithdrawalResult, caught error) {
	defer try.Return(&caught)
	var payload struct {
		SiteID             string `json:"siteId"`
		DocumentID         string `json:"documentId"`
		VisibilityRevision int    `json:"visibilityRevision"`
		DataEpoch          string `json:"dataEpoch"`
	}
	try.RejectIf(json.Unmarshal(input.Event.Payload, &payload) != nil || input.Event.EventType != "content.publication.withdrawn" || payload.SiteID != op.Actor.SiteID || payload.DocumentID != input.DocumentID || input.DocumentID != input.Event.SubjectID || payload.VisibilityRevision != input.VisibilityRevision || int64(input.VisibilityRevision) != input.Event.Revision || payload.DataEpoch != op.DataEpoch, platform.CodeValidation, false, "撤回事件引用或水位不一致")
	work, tx, cancel := try.Triple(indexer.BeginWrite(ctx, op))
	defer cancel()
	defer tx.Rollback()
	if !try.Value(indexer.ConsumeInbox(work, op, input.Event, tx)) {
		return HandleWithdrawalResult{}, nil
	}
	if !try.Value(advanceWatermark(work, tx, op, input.DocumentID, input.VisibilityRevision, true)) {
		try.IO(tx.Commit(), platform.CodeInternal, false, "旧撤回事件消费提交失败")
		return HandleWithdrawalResult{}, nil
	}
	try.Check(tree.Remove(work, tx, op, input.DocumentID))
	try.Check(overview.RequestRefresh(work, tx, op))
	try.IO(tx.Commit(), platform.CodeInternal, false, "撤回事件消费提交失败")
	return HandleWithdrawalResult{Removed: true}, nil
}

// advanceWatermark 按可见性版本丢弃乱序到达的旧事件；返回 false 表示事件已过时。
func advanceWatermark(ctx context.Context, tx *sql.Tx, op platform.OperationContext, documentID string, revision int, withdrawn bool) (_ bool, caught error) {
	defer try.Return(&caught)
	var known int
	err := tx.QueryRowContext(ctx, `SELECT visibility_revision FROM document_watermarks WHERE site_id=? AND data_epoch=? AND document_id=?`, op.Actor.SiteID, op.DataEpoch, documentID).Scan(&known)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, platform.NormalizeIOError(err, platform.CodeInternal, false, "发布消费水位读取失败")
	}
	if known >= revision {
		return false, nil
	}
	try.IO(platform.Exec(ctx, tx, `INSERT INTO document_watermarks(site_id,data_epoch,document_id,visibility_revision,withdrawn) VALUES(?,?,?,?,?) ON CONFLICT(site_id,data_epoch,document_id) DO UPDATE SET visibility_revision=excluded.visibility_revision,withdrawn=excluded.withdrawn`, op.Actor.SiteID, op.DataEpoch, documentID, revision, withdrawn), platform.CodeInternal, false, "发布消费水位保存失败")
	return true, nil
}
