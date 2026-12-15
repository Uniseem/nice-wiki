package trafficguard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/inbox"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/serviceclient"
	"nice-wiki/libs/platform/try"
)

const identityAuthorizationChangedEvent = "identity.authorization.changed"

type ConsumeIdentityEventInput struct {
	Event platform.EventEnvelope `json:"event"`
}

type ConsumeIdentityEventResult struct {
	Accepted bool `json:"accepted"`
}

type ConsumeEventsInput struct {
	ConsumerID  string `json:"consumerId"`
	MaxInFlight int    `json:"maxInFlight"`
}

type ConsumeEventsResult = platform.ConsumerRunResult

type PublishGuardEventsInput struct {
	Limit int `json:"limit"`
}

type PublishGuardEventsResult struct {
	Published int64 `json:"published"`
	Pending   int64 `json:"pending"`
}

type identityChangedPayload struct {
	AccountID          string             `json:"accountId"`
	SiteID             string             `json:"siteId"`
	PermissionRevision int64              `json:"permissionRevision"`
	CredentialRevision int64              `json:"credentialRevision"`
	Reason             string             `json:"reason"`
	OccurredAt         platform.Timestamp `json:"occurredAt"`
}

func decodeIdentityChangedPayload(raw json.RawMessage) (_ identityChangedPayload, caught error) {
	defer try.Return(&caught)
	var payload identityChangedPayload
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	try.RejectIf(decoder.Decode(&payload) != nil, platform.CodeValidation, false, "身份权限事件载荷无法解码")
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return identityChangedPayload{}, platform.NewError(platform.CodeValidation, false, "身份权限事件载荷包含多余字段")
	}
	try.RejectIf(!platform.ValidIdentifier(payload.AccountID) || !platform.ValidIdentifier(payload.SiteID) || payload.PermissionRevision < 0 || payload.CredentialRevision < 0, platform.CodeValidation, false, "身份权限事件标识或修订不合法")
	_, tsErr := platform.ParseTimestamp(payload.OccurredAt)
	try.RejectIf(tsErr != nil, platform.CodeValidation, false, "身份权限事件时间不合法")
	switch payload.Reason {
	case "permissions", "status", "password", "server_reset", "restore", "session":
	default:
		return identityChangedPayload{}, platform.NewError(platform.CodeValidation, false, "身份权限事件原因未登记")
	}
	return payload, nil
}

// ConsumeIdentityEvent 认领 identity.authorization.changed 事件并按单调最大修订更新本地标记。
func ConsumeIdentityEvent(ctx context.Context, op platform.OperationContext, in ConsumeIdentityEventInput) (_ ConsumeIdentityEventResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "traffic-guard" || op.Actor.Kind != "service", platform.CodeForbidden, false, "仅本域后台可处理身份事件")
	envelope := in.Event
	try.RejectIf(envelope.EventType != identityAuthorizationChangedEvent || envelope.EventVersion != 1 || envelope.Producer != "identity", platform.CodeValidation, false, "身份事件类型或生产方不符")
	try.RejectIf(envelope.DataEpoch != op.DataEpoch, platform.CodeVersionMismatch, false, "身份事件数据代次不一致")
	payload := try.Value(decodeIdentityChangedPayload(envelope.Payload))
	try.RejectIf(payload.SiteID != op.Actor.SiteID || payload.AccountID != envelope.SubjectID || payload.PermissionRevision != envelope.Revision, platform.CodeValidation, false, "身份事件站点、账号或权限修订与信封不一致")
	t := try.Value(beginGuardTransaction(ctx, op, true))
	defer t.close()
	fresh := try.Value(inbox.ClaimInboxBeforeWrite(t.ctx, t.tx, envelope, t.commit))
	if fresh {
		try.Replace(platform.Exec(t.ctx, t.tx, `INSERT INTO guard_identity_revisions(site_id,data_epoch,account_id,permission_revision) VALUES(?,?,?,?)
			ON CONFLICT(site_id,data_epoch,account_id) DO UPDATE SET permission_revision=MAX(guard_identity_revisions.permission_revision,excluded.permission_revision)`,
			payload.SiteID, op.DataEpoch, payload.AccountID, payload.PermissionRevision), loginDBError)
	}
	try.Check(t.commit())
	return ConsumeIdentityEventResult{Accepted: true}, nil
}

// ConsumeEvents 订阅 jobs 中的身份授权变更事件并幂等确认。
func ConsumeEvents(ctx context.Context, op platform.OperationContext, jobs *serviceclient.JobsClient, input ConsumeEventsInput) (_ ConsumeEventsResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "traffic-guard" || op.Actor.Kind != "service" || input.ConsumerID != "traffic-guard", platform.CodeForbidden, false, "仅本域后台可订阅风控事件")
	runtime, ok := ctx.Value(guardRuntimeKey{}).(GuardRuntime)
	try.RejectIf(!ok || jobs == nil || runtime.WriteWindow == nil || runtime.Runtime == nil, platform.CodeDependencyUnavailable, true, "风控事件订阅依赖未装配")
	validateAck := func(raw json.RawMessage) error {
		var ack struct {
			Acknowledged *bool `json:"acknowledged"`
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&ack) != nil || decoder.Decode(new(any)) != io.EOF || ack.Acknowledged == nil {
			return platform.NewError(platform.CodeIntegrityError, false, "事件确认回执损坏")
		}
		return nil
	}
	client := try.Value(inbox.NewEventConsumer(jobs, validateAck))
	validatePayload := func(eventType string, version int, payload json.RawMessage) error {
		if eventType != identityAuthorizationChangedEvent || version != 1 {
			return platform.NewError(platform.CodeValidation, false, "风控事件类型或版本未登记")
		}
		_, err := decodeIdentityChangedPayload(payload)
		return err
	}
	handlers := platform.EventHandlerRegistry{
		identityAuthorizationChangedEvent: func(work context.Context, delivery platform.EventDelivery) error {
			current, ok := platform.OperationContextFrom(work)
			if !ok {
				current = op
			}
			_, err := ConsumeIdentityEvent(WithGuardRuntime(work, runtime), current, ConsumeIdentityEventInput{Event: delivery.Envelope})
			return err
		},
	}
	maxInFlight := input.MaxInFlight
	if maxInFlight <= 0 {
		maxInFlight = 1
	}
	config := platform.ConsumerConfig{
		ConsumerID:      "traffic-guard",
		SiteID:          op.Actor.SiteID,
		Events:          []string{identityAuthorizationChangedEvent + "@1"},
		MaxInFlight:     maxInFlight,
		ValidatePayload: validatePayload,
		Runtime:         runtime.Runtime,
		AdmitBatch:      runtime.AdmitBusiness,
		AdmitDelivery:   runtime.AdmitBusiness,
	}
	return inbox.RunConsumerWithResult(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op), client, config, handlers)
}

// PublishGuardEvents 将本域 outbox 事件批量转发到 jobs。
func PublishGuardEvents(ctx context.Context, op platform.OperationContext, jobs *serviceclient.JobsClient, input PublishGuardEventsInput) (_ PublishGuardEventsResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(op.CallerService != "traffic-guard" || op.Actor.Kind != "service", platform.CodeForbidden, false, "仅本域后台可转发风控事件")
	runtime, ok := ctx.Value(guardRuntimeKey{}).(GuardRuntime)
	try.RejectIf(!ok || runtime.Store == nil || runtime.Store.db == nil || jobs == nil || runtime.WriteWindow == nil, platform.CodeDependencyUnavailable, true, "风控事件转发依赖未装配")
	limit := input.Limit
	if limit <= 0 {
		limit = 100
	}
	result := try.Value(outbox.RunRelayBatch(platform.WithOperationContext(platform.WithPortalProof(ctx, ""), op), outbox.NewStore(runtime.Store.db), outbox.NewEventPublisher(jobs), platform.RelayConfig{
		BatchLimit:     limit,
		PollMillis:     1000,
		AdmitBatch:     runtime.AdmitBusiness,
		BindEventScope: runtime.BindOutboxEventScope,
		Runtime:        runtime.WriteWindow,
	}))
	return PublishGuardEventsResult{Published: result.Relayed, Pending: result.Pending}, nil
}

// NewBackgroundTasks 装配风控服务的 outbox 转发与身份授权变更订阅任务；站点初始化前等待真实 siteId。
func NewBackgroundTasks(runtime GuardRuntime, siteClient *serviceclient.SiteConfigClient, jobsClient *serviceclient.JobsClient, epoch Identifier) []platform.BackgroundTask {
	if runtime.Store == nil || siteClient == nil || jobsClient == nil || !platform.ValidIdentifier(epoch) {
		return nil
	}
	resolveSite := func(ctx context.Context) (string, bool) {
		work, cancel := context.WithTimeout(platform.WithPortalProof(ctx, ""), 3*time.Second)
		defer cancel()
		deadline, _ := work.Deadline()
		id := platform.NewIdentifier()
		op := platform.OperationContext{
			RequestID: id, OperationID: id, RootOperationID: id, CallerService: "traffic-guard",
			DataEpoch: epoch, Deadline: deadline.UTC().Format(time.RFC3339Nano),
			Actor: platform.AuthContext{Kind: "service", SubjectID: "traffic-guard", SiteID: "system", ExpiresAt: deadline.UTC().Format(time.RFC3339Nano), Grants: []string{}},
		}
		raw, err := siteClient.ReadSiteConfig(platform.WithOperationContext(work, op))
		if err != nil {
			return "", false
		}
		var result struct {
			Config struct {
				SiteID string `json:"siteId"`
			} `json:"config"`
		}
		if json.Unmarshal(raw, &result) != nil || !platform.ValidIdentifier(result.Config.SiteID) {
			return "", false
		}
		return result.Config.SiteID, true
	}
	waitSite := func(ctx context.Context) (string, bool) {
		for {
			if siteID, ok := resolveSite(ctx); ok {
				return siteID, true
			}
			select {
			case <-ctx.Done():
				return "", false
			case <-time.After(2 * time.Second):
			}
		}
	}
	serviceOp := func(siteID string, ttl time.Duration) platform.OperationContext {
		return platform.BackgroundOperation("traffic-guard", siteID, epoch, time.Now().UTC().Add(ttl))
	}
	return []platform.BackgroundTask{
		{
			Name: "traffic-guard.outbox",
			Run: func(ctx context.Context) error {
				siteID, ok := waitSite(ctx)
				if !ok {
					return nil
				}
				return lifecycle.RunRecoveryLoop(ctx, platform.RecoveryLoopConfig{
					AdmitBatch: runtime.AdmitBusiness,
					PollMillis: 1000,
					Runtime:    runtime.WriteWindow,
					Recover: func(tick context.Context) error {
						op := serviceOp(siteID, 30*time.Second)
						_, err := PublishGuardEvents(WithGuardRuntime(tick, runtime), op, jobsClient, PublishGuardEventsInput{Limit: 100})
						return err
					},
				})
			},
		},
		{
			Name: "traffic-guard.events",
			Run: func(ctx context.Context) error {
				siteID, ok := waitSite(ctx)
				if !ok {
					return nil
				}
				op := serviceOp(siteID, 24*time.Hour)
				_, err := ConsumeEvents(WithGuardRuntime(ctx, runtime), op, jobsClient, ConsumeEventsInput{ConsumerID: "traffic-guard", MaxInFlight: 1})
				return err
			},
		},
	}
}
