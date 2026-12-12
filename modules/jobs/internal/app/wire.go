// Package app 装配 jobs 域的目录布局、服务身份信任锚、运行权威客户端
// 与 HTTP 容器；不承载任务、事件、死信、定时领域规则。
package app

import (
	"context"
	"encoding/json"
	"sort"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/apivalidate"
	"nice-wiki/libs/platform/lifecycle"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/serviceclient"
	jobs "nice-wiki/modules/jobs/internal"
	"nice-wiki/modules/jobs/internal/gen"
	"nice-wiki/modules/jobs/internal/transport"
)

// ModuleSlug 是本域服务身份；配置指向其他域时拒绝装配。
const ModuleSlug = "jobs"

// BuildApplication 校验 jobs 启动配置，装配服务依赖与业务入口。
func BuildApplication(ctx context.Context, config platform.ServiceConfig) (*transport.Application, error) {
	if config.Module != ModuleSlug {
		return nil, platform.NewError(platform.CodeValidation, false, "配置module与本域服务身份不符")
	}
	if err := lifecycle.EnsureDataLayout(config.DataRoot); err != nil {
		return nil, err
	}
	anchors, key, err := lifecycle.LoadServiceReferences(config)
	if err != nil {
		return nil, err
	}
	if anchors.ServiceKeyID(ModuleSlug, key.KeyID) == "" {
		return nil, platform.NewError(platform.CodeDependencyUnavailable, true, "本域服务身份未登记在信任锚中")
	}
	runtimeAuthority, view, err := lifecycle.OpenRuntime(ctx, config, key)
	if err != nil {
		return nil, err
	}
	openedDataEpoch := view.DataEpoch

	// 实际建立已完成管理映射，并由统一工厂核完整规格；缺其他handler
	// 仍拒绝启动，不能把已完成切片裸挂成可用服务。
	spec, err := gen.GetSwagger()
	if err != nil {
		return nil, platform.NewError(platform.CodeIntegrityError, false, "本域内嵌接口规格不可读")
	}
	identityBase := config.Dependencies["identity"]
	if identityBase == "" {
		return nil, platform.NewError(platform.CodeDependencyUnavailable, true, "任务管理缺少identity地址")
	}
	identity := serviceclient.NewIdentityClient(identityBase, ModuleSlug, key)
	store, err := jobs.OpenDatabase(config.DataRoot)
	if err != nil {
		return nil, err
	}
	storeOwnedByApplication := false
	defer func() {
		if !storeOwnedByApplication {
			_ = store.Close()
		}
	}()
	siteValidator, err := apivalidate.NewPayloadValidator([]byte(gen.PayloadValidationSpec), "QueueSiteConfigResult")
	if err != nil {
		return nil, err
	}
	siteClient := serviceclient.NewSiteConfigClient(config.Dependencies["site-config"], ModuleSlug, key)
	siteID := func(ctx context.Context, epoch platform.Identifier) (string, error) {
		return ReadQueueSiteID(ctx, siteClient, string(epoch), siteValidator)
	}
	recovery, err := NewOwnerRecoveryChecker(config, key, siteID)
	if err != nil {
		return nil, err
	}
	admission := lifecycle.NewAdmission(ModuleSlug, lifecycle.CachedRuntime(runtimeAuthority), openedDataEpoch)
	jobs.InstallStore(store, admission, identity, recovery, siteID)
	// self publisher按配置可选；缺失时保留outbox，不让Relay任务错误终止整个进程。
	var publisher platform.EventPublisher
	if selfBase := config.Dependencies[ModuleSlug]; selfBase != "" {
		publisher = outbox.NewEventPublisher(serviceclient.NewJobsClient(selfBase, ModuleSlug, key))
	}
	operation := func(work context.Context, epoch platform.Identifier) (context.Context, platform.OperationContext, error) {
		if !platform.ValidIdentifier(epoch) {
			return nil, platform.OperationContext{}, platform.NewError(platform.CodeVersionMismatch, false, "后台任务数据代次不可用")
		}
		deadline, ok := work.Deadline()
		if !ok {
			deadline = time.Now().UTC().Add(30 * time.Second)
		}
		id := platform.NewIdentifier()
		expires := deadline.UTC().Format(time.RFC3339Nano)
		op := platform.OperationContext{
			RequestID: id, OperationID: id, RootOperationID: id, CallerService: ModuleSlug,
			DataEpoch: epoch, Deadline: expires, CostClass: platform.CostClassBackground,
			Actor: platform.AuthContext{Kind: "service", SubjectID: ModuleSlug, SiteID: "system", ExpiresAt: expires, Grants: []string{}},
		}
		return platform.WithOperationContext(work, op), op, nil
	}
	periodic := func(name string, pollMillis int, run func(context.Context, platform.OperationContext, platform.RuntimeView) error) platform.BackgroundTask {
		return platform.BackgroundTask{Name: name, Run: func(ctx context.Context) error {
			return lifecycle.RunRecoveryLoop(ctx, platform.RecoveryLoopConfig{
				AdmitBatch: admission.AdmitBusiness, PollMillis: pollMillis, Runtime: admission.WriteRuntime,
				Recover: func(work context.Context) error {
					view, err := admission.Runtime(work)
					if err != nil {
						return err
					}
					bound, op, err := operation(work, view.DataEpoch)
					if err != nil {
						return err
					}
					return run(bound, op, view)
				},
			})
		}}
	}
	purgeNext := time.Time{}
	backgroundTasks := []platform.BackgroundTask{
		periodic("jobs.ArchivePreviousRetries", 1000, func(ctx context.Context, op platform.OperationContext, view platform.RuntimeView) error {
			_, err := jobs.ArchivePreviousRetries(ctx, op, jobs.ArchivePreviousRetriesInput{Now: time.Now().UTC(), BatchSize: 100, DataEpoch: view.DataEpoch})
			return err
		}),
		periodic("jobs.ReapExpiredLeases", 5000, func(ctx context.Context, op platform.OperationContext, view platform.RuntimeView) error {
			_, err := jobs.ReapExpiredLeases(ctx, op, jobs.ReapExpiredLeasesInput{Now: time.Now().UTC(), DataEpoch: view.DataEpoch})
			return err
		}),
		periodic("jobs.TickSchedules", 1000, func(ctx context.Context, op platform.OperationContext, view platform.RuntimeView) error {
			_, err := jobs.TickSchedules(ctx, op, jobs.TickSchedulesInput{Now: time.Now().UTC(), DataEpoch: view.DataEpoch})
			return err
		}),
		periodic("jobs.RequeueExpiredDeliveries", 5000, func(ctx context.Context, op platform.OperationContext, view platform.RuntimeView) error {
			_, err := jobs.RequeueExpiredDeliveries(ctx, op, jobs.RequeueExpiredDeliveriesInput{Limit: 100, DataEpoch: view.DataEpoch})
			return err
		}),
		periodic("jobs.PurgeExpiredHistory", 60000, func(ctx context.Context, op platform.OperationContext, view platform.RuntimeView) error {
			now := time.Now().UTC()
			if !purgeNext.IsZero() && now.Before(purgeNext) {
				return nil
			}
			if _, err := jobs.PurgeExpiredHistory(ctx, op, jobs.PurgeExpiredHistoryInput{Now: now, BatchSize: 500}); err != nil {
				return err
			}
			purgeNext = now.Add(24 * time.Hour)
			return nil
		}),
		{Name: "jobs.RelayOutbox", Run: func(ctx context.Context) error {
			if publisher == nil {
				<-ctx.Done()
				return nil
			}
			view, err := admission.Runtime(ctx)
			if err != nil {
				return err
			}
			bound, op, err := operation(ctx, view.DataEpoch)
			if err != nil {
				return err
			}
			return jobs.RelayOutbox(bound, op, publisher)
		}},
	}

	handlers := jobs.NewManagementHandlers(key)
	for id, handler := range jobs.NewEventHandlers() {
		handlers[id] = handler
	}
	for id, handler := range jobs.NewLeaseHandlers() {
		handlers[id] = handler
	}
	for id, handler := range jobs.NewQueueHandlers() {
		handlers[id] = handler
	}
	for id, handler := range jobs.NewProgressHandlers() {
		handlers[id] = handler
	}
	for id, handler := range jobs.NewScheduleHandlers() {
		handlers[id] = handler
	}
	application := transport.NewApplication(config, anchors, runtimeAuthority, openedDataEpoch)
	for id, handler := range application.ControlHandlers() {
		handlers[id] = handler
	}
	queueCallers := make([]string, 0)
	queueOwners := make(map[string]bool)
	scheduleOwners := make([]string, 0)
	seenScheduleOwner := map[string]bool{}
	for _, definition := range gen.JobTypes {
		if !queueOwners[definition.Owner] {
			queueOwners[definition.Owner] = true
			queueCallers = append(queueCallers, definition.Owner)
		}
		if definition.Schedule != "" && !seenScheduleOwner[definition.Owner] {
			seenScheduleOwner[definition.Owner] = true
			scheduleOwners = append(scheduleOwners, definition.Owner)
		}
	}
	producerCallers := make([]string, 0)
	consumerCallers := make([]string, 0)
	seenProducer := map[string]bool{}
	seenConsumer := map[string]bool{}
	for _, event := range gen.EventTypes {
		if !seenProducer[event.Producer] {
			seenProducer[event.Producer] = true
			producerCallers = append(producerCallers, event.Producer)
		}
		for _, consumer := range event.Consumers {
			if !seenConsumer[consumer] {
				seenConsumer[consumer] = true
				consumerCallers = append(consumerCallers, consumer)
			}
		}
	}
	sort.Strings(queueCallers)
	sort.Strings(scheduleOwners)
	sort.Strings(producerCallers)
	sort.Strings(consumerCallers)
	readJobCallers := append([]string{"portal"}, queueCallers...)
	createScheduleCallers := append([]string{"portal"}, scheduleOwners...)
	router, err := apivalidate.NewServiceHandler(spec, platform.ServiceBoundaryConfig{
		Self:            ModuleSlug,
		Anchors:         anchors,
		Runtime:         lifecycle.CachedRuntime(runtimeAuthority),
		AdmitBusiness:   admission.AdmitBusiness,
		OpenedDataEpoch: openedDataEpoch,
		AllowedCallers: map[string][]string{
			"createJob": queueCallers,
			"claimJob":  queueCallers, "startJob": queueCallers, "heartbeatJob": queueCallers, "checkLease": queueCallers, "completeJob": queueCallers, "failJob": queueCallers,
			"publishEvent": producerCallers, "acknowledgeEvent": consumerCallers, "subscribeEvents": consumerCallers,
			"listJobs":       {"portal"},
			"cancelJob":      {"portal", "knowledge", "memory", "qa"},
			"readJob":        readJobCallers,
			"listDeliveries": {"portal"},
			"replayDelivery": {"portal"},
			"retryJob":       {"portal"},
			"streamProgress": {"portal"},
			"createSchedule": createScheduleCallers,
			"listSchedules":  {"portal"},
			"updateSchedule": {"portal"},
		},
		ServiceActorCallers: map[string][]string{
			"cancelJob": {"knowledge", "memory", "qa"},
			"createJob": queueCallers,
			"readJob":   queueCallers,
			"claimJob":  queueCallers, "startJob": queueCallers, "heartbeatJob": queueCallers, "checkLease": queueCallers, "completeJob": queueCallers, "failJob": queueCallers,
			"createSchedule": scheduleOwners,
		},
		MaintenanceOperations: map[string]bool{"heartbeatJob": true, "checkLease": true, "completeJob": true, "failJob": true},
		Authorize:             apivalidate.NewIdentityAuthorizer(identity),
	}, handlers)
	if err != nil {
		return nil, err
	}
	readiness := func(work context.Context) (transport.ReadinessEvidence, error) {
		runtimeView, err := lifecycle.ReadRuntime(work, runtimeAuthority)
		if err != nil {
			return transport.ReadinessEvidence{}, err
		}
		if runtimeView.DataEpoch != openedDataEpoch {
			return transport.ReadinessEvidence{}, platform.NewError(platform.CodeVersionMismatch, true, "就绪读取发现数据代次变化")
		}
		deadline := time.Now().UTC().Add(1500 * time.Millisecond)
		if current, ok := work.Deadline(); ok && current.Before(deadline) {
			deadline = current
		}
		id := platform.NewIdentifier()
		op := platform.OperationContext{
			RequestID: id, OperationID: id, RootOperationID: id, CallerService: ModuleSlug,
			DataEpoch: runtimeView.DataEpoch, Deadline: deadline.UTC().Format(time.RFC3339Nano),
			Actor: platform.AuthContext{Kind: "service", SubjectID: ModuleSlug, SiteID: "system", ExpiresAt: deadline.UTC().Format(time.RFC3339Nano)},
		}
		raw, err := siteClient.ReadSiteConfig(platform.WithOperationContext(work, op))
		if err != nil {
			return transport.ReadinessEvidence{}, err
		}
		if err := siteValidator(raw); err != nil {
			return transport.ReadinessEvidence{}, platform.NewError(platform.CodeIntegrityError, false, "就绪读取的站点配置不符合合同")
		}
		var response struct {
			Config struct {
				Initialized bool `json:"initialized"`
			} `json:"config"`
		}
		if err := json.Unmarshal(raw, &response); err != nil {
			return transport.ReadinessEvidence{}, platform.NewError(platform.CodeIntegrityError, false, "就绪读取的站点配置不可解码")
		}
		journalRecovered, safePoint, publicRequestsAllowed, err := store.ReadReadinessEvidence(runtimeView, response.Config.Initialized)
		if err != nil {
			return transport.ReadinessEvidence{}, err
		}
		return transport.ReadinessEvidence{
			Runtime: runtimeView, Initialized: response.Config.Initialized,
			JournalRecovered: journalRecovered, SafePoint: safePoint, PublicRequestsAllowed: publicRequestsAllowed,
		}, nil
	}
	if err = application.Install(router, store, backgroundTasks, readiness); err != nil {
		return nil, err
	}
	storeOwnedByApplication = true
	return application, nil
}
