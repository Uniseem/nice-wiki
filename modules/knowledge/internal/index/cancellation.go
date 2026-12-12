package index

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/outbox"
	"nice-wiki/libs/platform/try"
)

// CancelBuildSideEffects 只处理已持久cancel_requested的本域构建；不退款、不删未知付费引用。
func CancelBuildSideEffects(ctx context.Context, op OperationContext, buildID string) (caught error) {
	defer try.Return(&caught)
	runtime := try.Value(RuntimeFromContext(ctx))
	tx, err := runtime.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Map(err, storageError)
	record, err := ReadBuildRecord(ctx, tx, op, buildID)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	var job sql.NullString
	var state string
	var requested int
	var operationRaw []byte
	err = tx.QueryRowContext(ctx, `SELECT job_id,dispatch_state,cancel_requested,operation_json FROM build_dispatches WHERE build_id=?`, buildID).Scan(&job, &state, &requested, &operationRaw)
	if err == sql.ErrNoRows && string(record.Build.State) == "active" {
		_ = tx.Rollback()
		return nil
	}
	if err != nil {
		_ = tx.Rollback()
		return storageError(err)
	}
	if requested == 0 || state == "cancelled" || state == "completed" {
		_ = tx.Rollback()
		return nil
	}
	ids := []string{}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT invocation_id FROM model_steps WHERE site_id=? AND data_epoch=? AND owner_id=? AND invocation_id IS NOT NULL AND state NOT IN ('completed','failed','cancelled')`, op.Actor.SiteID, op.DataEpoch, buildID)
	if err != nil {
		_ = tx.Rollback()
		return storageError(err)
	}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			_ = tx.Rollback()
			return storageError(err)
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	_ = tx.Rollback()
	try.Map(err, storageError)
	try.RejectIf(state == "dispatching" && !job.Valid, platform.CodeDependencyUnavailable, true, "原任务接受结果尚未知，保留取消意图等待原回执或worker认领")
	children, err := runtime.DB.QueryContext(ctx, `SELECT d.extraction_id FROM extraction_dispatches d WHERE d.cancel_requested=1 AND d.dispatch_state NOT IN ('cancelled','completed') AND d.extraction_id IN (SELECT extraction_id FROM extraction_origins WHERE build_id=?) ORDER BY d.extraction_id`, buildID)
	try.Map(err, storageError)
	childIDs := []string{}
	for children.Next() {
		var id string
		if err = children.Scan(&id); err != nil {
			children.Close()
			return storageError(err)
		}
		childIDs = append(childIDs, id)
	}
	err = children.Err()
	children.Close()
	try.Map(err, storageError)
	for _, id := range childIDs {
		err = CancelExtractionSideEffects(ctx, op, id)
		try.Check(err)
	}
	var original OperationContext
	try.RejectIf(json.Unmarshal(operationRaw, &original) != nil || original.DataEpoch != op.DataEpoch || original.Actor.SiteID != op.Actor.SiteID, platform.CodeIntegrityError, false, "取消的原任务归属损坏")
	service := op
	service.RootOperationID = original.RootOperationID
	service.CallerService = "knowledge"
	service.Actor = platform.AuthContext{SubjectID: "knowledge", Kind: "service", SiteID: op.Actor.SiteID, ExpiresAt: op.Deadline, Grants: []string{}}
	work := platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service)
	if job.Valid {
		try.RejectIf(runtime.Jobs == nil || runtime.Validators["JobsCancelJobResult"] == nil, platform.CodeDependencyUnavailable, false, "任务取消生产方未装配")
		key := "knowledge.cancel.job." + platform.HashBytes([]byte(buildID))
		raw, err := runtime.Jobs.CancelJob(work, job.String, struct{}{}, key)
		try.Check(err)
		err = runtime.Validators["JobsCancelJobResult"](raw)
		try.Check(err)
		var result struct {
			State string `json:"state"`
		}
		try.RejectIf(json.Unmarshal(raw, &result) != nil, platform.CodeIntegrityError, false, "任务取消回执不可读")
		switch result.State {
		case "cancelled", "cancel-requested", "succeeded", "failed", "dead-letter", "orphan":
		default:
			return platform.NewError(platform.CodeIntegrityError, false, "任务取消未确认或状态未知")
		}
	}
	for _, id := range ids {
		try.RejectIf(runtime.InferenceClient == nil, platform.CodeDependencyUnavailable, false, "公共模型取消适配未装配")
		key := "knowledge.cancel.model." + platform.HashBytes([]byte(buildID+":"+id))
		err = runtime.InferenceClient.CancelInference(work, key, id, "knowledge.cancelled")
		try.Check(err)
	}
	write, update, cancel, err := BeginIndexWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer update.Rollback()
	// pending尚未RPC的意图与已请求取消的任务均停止新派发；未知模型结果仍原样保留。
	_, err = update.ExecContext(write, `UPDATE build_dispatches SET dispatch_state='cancelled',updated_at=? WHERE build_id=? AND cancel_requested=1 AND dispatch_state<>'dispatching'`, platform.Now(), buildID)
	try.Map(err, storageError)
	err = update.Commit()
	try.Map(err, storageError)
	return nil
}

func CancelDocumentSideEffects(ctx context.Context, op OperationContext, documentID string) (caught error) {
	defer try.Return(&caught)
	runtime := try.Value(RuntimeFromContext(ctx))
	rows, err := runtime.DB.QueryContext(ctx, `SELECT d.build_id FROM build_dispatches d JOIN builds b ON b.build_id=d.build_id WHERE b.site_id=? AND b.data_epoch=? AND b.document_id=? AND d.cancel_requested=1 AND d.dispatch_state NOT IN ('cancelled','completed') ORDER BY d.build_id`, op.Actor.SiteID, op.DataEpoch, documentID)
	try.Map(err, storageError)
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return storageError(err)
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	try.Map(err, storageError)
	for _, id := range ids {
		err = CancelBuildSideEffects(ctx, op, id)
		try.Check(err)
	}
	return nil
}

// CancelUnusedExtractions 与原构建取消同事务；仍有另一原批准构建使用的提取继续独立执行。
func CancelUnusedExtractions(ctx context.Context, tx *sql.Tx, op OperationContext, buildID string) (caught error) {
	defer try.Return(&caught)
	if _, err := tx.ExecContext(ctx, `UPDATE execution_records SET cancel_requested=1 WHERE object_id=? AND job_type='knowledge.build' AND site_id=? AND data_epoch=?`, buildID, op.Actor.SiteID, op.DataEpoch); err != nil {
		return storageError(err)
	}
	_, err := tx.ExecContext(ctx, `UPDATE extractions SET cancelled=1,state='failed',failure_code=?,lease_id='',lease_until='' WHERE site_id=? AND data_epoch=? AND state NOT IN ('ready','unsupported') AND extraction_id IN (SELECT extraction_id FROM extraction_origins WHERE build_id=?) AND NOT EXISTS(SELECT 1 FROM extraction_origins o JOIN builds b ON b.build_id=o.build_id WHERE o.extraction_id=extractions.extraction_id AND b.cancelled=0 AND b.state NOT IN ('failed','superseded','cancelled'))`, platform.CodeCancelled, op.Actor.SiteID, op.DataEpoch, buildID)
	try.Map(err, storageError)
	_, err = tx.ExecContext(ctx, `UPDATE extraction_dispatches SET cancel_requested=1,updated_at=? WHERE extraction_id IN (SELECT extraction_id FROM extractions WHERE site_id=? AND data_epoch=? AND cancelled=1)`, platform.Now(), op.Actor.SiteID, op.DataEpoch)
	try.Map(err, storageError)
	_, err = tx.ExecContext(ctx, `UPDATE execution_records SET cancel_requested=1 WHERE job_type='knowledge.extract' AND site_id=? AND data_epoch=? AND object_id IN (SELECT extraction_id FROM extractions WHERE site_id=? AND data_epoch=? AND cancelled=1)`, op.Actor.SiteID, op.DataEpoch, op.Actor.SiteID, op.DataEpoch)
	try.Map(err, storageError)
	return nil
}

// CancelExtractionSideEffects 只取消原已持久意图及真实调用，不删除unknown或共享的有效任务。
func CancelExtractionSideEffects(ctx context.Context, op OperationContext, id string) (caught error) {
	defer try.Return(&caught)
	runtime := try.Value(RuntimeFromContext(ctx))
	read, err := runtime.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	try.Map(err, storageError)
	original, state, _, site, cancelled, err := ApprovedJobInput(ctx, read, "knowledge.extract", id)
	if err != nil {
		read.Rollback()
		return err
	}
	if site != op.Actor.SiteID || original.Operation.DataEpoch != op.DataEpoch {
		read.Rollback()
		return platform.NewError(platform.CodeForbidden, false, "提取取消不属于本站同代")
	}
	if !cancelled || state == "cancelled" || state == "completed" {
		read.Rollback()
		return nil
	}
	ids := []string{}
	rows, err := read.QueryContext(ctx, `SELECT invocation_id FROM model_steps WHERE site_id=? AND data_epoch=? AND owner_id=? AND invocation_id IS NOT NULL AND state NOT IN ('completed','failed','cancelled') ORDER BY invocation_id`, site, op.DataEpoch, id)
	if err != nil {
		read.Rollback()
		return storageError(err)
	}
	for rows.Next() {
		var invocation string
		if err = rows.Scan(&invocation); err != nil {
			rows.Close()
			read.Rollback()
			return storageError(err)
		}
		ids = append(ids, invocation)
	}
	err = rows.Err()
	rows.Close()
	read.Rollback()
	try.Map(err, storageError)
	try.RejectIf(state == "dispatching" && original.JobID == "", platform.CodeDependencyUnavailable, false, "提取原接受结果未知，保留取消意图")
	service := op
	service.RootOperationID = original.Operation.RootOperationID
	service.CallerService = "knowledge"
	service.Actor = platform.AuthContext{SubjectID: "knowledge", Kind: "service", SiteID: site, ExpiresAt: op.Deadline, Grants: []string{}}
	work := platform.WithOperationContext(platform.WithPortalProof(ctx, ""), service)
	if original.JobID != "" {
		try.RejectIf(runtime.Jobs == nil || runtime.Validators["JobsCancelJobResult"] == nil, platform.CodeDependencyUnavailable, false, "提取取消生产方未装配")
		raw, err := runtime.Jobs.CancelJob(work, original.JobID, struct{}{}, "knowledge.cancel.extract."+id)
		try.Check(err)
		err = runtime.Validators["JobsCancelJobResult"](raw)
		try.Check(err)
		var response struct {
			State string `json:"state"`
		}
		try.RejectIf(json.Unmarshal(raw, &response) != nil, platform.CodeIntegrityError, false, "提取取消回执不可读")
		switch response.State {
		case "cancelled", "cancel-requested", "succeeded", "failed", "dead-letter", "orphan":
		default:
			return platform.NewError(platform.CodeIntegrityError, false, "提取取消回执未知")
		}
	}
	for _, invocation := range ids {
		try.RejectIf(runtime.InferenceClient == nil, platform.CodeDependencyUnavailable, false, "提取模型取消未装配")
		err = runtime.InferenceClient.CancelInference(work, "knowledge.cancel.extract.model."+platform.HashBytes([]byte(id+":"+invocation)), invocation, "knowledge.cancelled")
		try.Check(err)
	}
	save, tx, cancel, err := BeginIndexWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	_, err = tx.ExecContext(save, `UPDATE extraction_dispatches SET dispatch_state='cancelled',updated_at=? WHERE extraction_id=? AND cancel_requested=1 AND dispatch_state<>'dispatching'`, platform.Now(), id)
	try.Map(err, storageError)
	err = tx.Commit()
	try.Map(err, storageError)
	return nil
}

type RetireDocumentIndexInput struct {
	DocumentID         string                 `json:"documentId"`
	VisibilityRevision int                    `json:"visibilityRevision"`
	EventID            string                 `json:"eventId"`
	Event              platform.EventEnvelope `json:"event"`
}
type RetireDocumentIndexResult struct {
	Retired int `json:"retired"`
}

// RetireDocumentIndex 先关闭本域活动指针与旧租约，取消意图随同事件原子保存。
func RetireDocumentIndex(ctx context.Context, op OperationContext, input RetireDocumentIndexInput) (_ RetireDocumentIndexResult, caught error) {
	defer try.Return(&caught)
	var payload struct {
		SiteID             string `json:"siteId"`
		DocumentID         string `json:"documentId"`
		VisibilityRevision int    `json:"visibilityRevision"`
		DataEpoch          string `json:"dataEpoch"`
	}
	try.RejectIf(json.Unmarshal(input.Event.Payload, &payload) != nil || input.Event.EventType != "content.publication.withdrawn" || input.EventID != input.Event.EventID || payload.SiteID != op.Actor.SiteID || payload.DocumentID != input.DocumentID || input.DocumentID != input.Event.SubjectID || payload.VisibilityRevision != input.VisibilityRevision || int64(input.VisibilityRevision) != input.Event.Revision || payload.DataEpoch != op.DataEpoch, platform.CodeValidation, false, "撤回事件引用或水位不一致")
	work, tx, cancel, err := BeginIndexWrite(ctx, op)
	try.Check(err)
	defer cancel()
	defer tx.Rollback()
	consumed, err := ConsumeInbox(work, op, ConsumeInboxInput{Event: input.Event}, tx)
	try.Check(err)
	if consumed.Duplicate {
		_ = tx.Rollback()
		cancel()
		err = CancelDocumentSideEffects(ctx, op, input.DocumentID)
		try.Check(err)
		return RetireDocumentIndexResult{}, nil
	}
	var known int
	err = tx.QueryRowContext(work, `SELECT visibility_revision FROM document_watermarks WHERE site_id=? AND data_epoch=? AND document_id=?`, op.Actor.SiteID, op.DataEpoch, input.DocumentID).Scan(&known)
	if err != nil && err != sql.ErrNoRows {
		return RetireDocumentIndexResult{}, storageError(err)
	}
	if known >= input.VisibilityRevision {
		err = tx.Commit()
		try.Map(err, storageError)
		cancel()
		err = CancelDocumentSideEffects(ctx, op, input.DocumentID)
		try.Check(err)
		return RetireDocumentIndexResult{}, nil
	}
	_, err = tx.ExecContext(work, `INSERT INTO document_watermarks(site_id,data_epoch,document_id,visibility_revision,withdrawn) VALUES(?,?,?,?,1) ON CONFLICT(site_id,data_epoch,document_id) DO UPDATE SET visibility_revision=excluded.visibility_revision,withdrawn=1`, op.Actor.SiteID, op.DataEpoch, input.DocumentID, input.VisibilityRevision)
	try.Map(err, storageError)
	rows, err := tx.QueryContext(work, `SELECT build_id FROM active_indexes WHERE site_id=? AND data_epoch=? AND document_id=? ORDER BY space_id`, op.Actor.SiteID, op.DataEpoch, input.DocumentID)
	try.Map(err, storageError)
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return RetireDocumentIndexResult{}, storageError(err)
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	try.Map(err, storageError)
	active := []BuildRecord{}
	for _, id := range ids {
		row := try.Value(ReadBuildRecord(work, tx, op, id))
		active = append(active, row)
	}
	count := len(active)
	now := time.Now().UTC()
	_, err = tx.ExecContext(work, `UPDATE builds SET generation_state='retired',retired_at_ns=?,cancelled=CASE WHEN state='active' THEN cancelled ELSE 1 END,lease_id='',lease_until='',state=CASE WHEN state='active' THEN state ELSE 'superseded' END WHERE site_id=? AND data_epoch=? AND document_id=? AND state NOT IN ('failed','cancelled','superseded')`, now.UnixNano(), op.Actor.SiteID, op.DataEpoch, input.DocumentID)
	try.Map(err, storageError)
	_, err = tx.ExecContext(work, `UPDATE build_dispatches SET cancel_requested=1,updated_at=? WHERE build_id IN (SELECT build_id FROM builds WHERE site_id=? AND data_epoch=? AND document_id=?)`, now.Format(time.RFC3339Nano), op.Actor.SiteID, op.DataEpoch, input.DocumentID)
	try.Map(err, storageError)
	_, err = tx.ExecContext(work, `UPDATE execution_records SET cancel_requested=1 WHERE site_id=? AND data_epoch=? AND job_type='knowledge.build' AND object_id IN (SELECT build_id FROM builds WHERE site_id=? AND data_epoch=? AND document_id=?)`, op.Actor.SiteID, op.DataEpoch, op.Actor.SiteID, op.DataEpoch, input.DocumentID)
	try.Map(err, storageError)
	cancelledRows, err := tx.QueryContext(work, `SELECT build_id FROM builds WHERE site_id=? AND data_epoch=? AND document_id=? AND cancelled=1`, op.Actor.SiteID, op.DataEpoch, input.DocumentID)
	try.Map(err, storageError)
	cancelledIDs := []string{}
	for cancelledRows.Next() {
		var id string
		if err = cancelledRows.Scan(&id); err != nil {
			cancelledRows.Close()
			return RetireDocumentIndexResult{}, storageError(err)
		}
		cancelledIDs = append(cancelledIDs, id)
	}
	err = cancelledRows.Err()
	cancelledRows.Close()
	try.Map(err, storageError)
	for _, id := range cancelledIDs {
		err = CancelUnusedExtractions(work, tx, op, id)
		try.Check(err)
	}
	_, err = tx.ExecContext(work, `DELETE FROM active_indexes WHERE site_id=? AND data_epoch=? AND document_id=?`, op.Actor.SiteID, op.DataEpoch, input.DocumentID)
	try.Map(err, storageError)
	for _, row := range active {
		payloadRaw, _ := json.Marshal(map[string]any{"documentId": input.DocumentID, "publishedRevisionId": row.Build.Document.PublishedRevisionId, "visibilityRevision": input.VisibilityRevision, "spaceId": row.Build.Space.SpaceId, "dataEpoch": op.DataEpoch})
		eventID := "index.retired." + platform.HashBytes([]byte(input.EventID+":"+row.Build.BuildId))
		err = outbox.EnqueueEvent(tx, platform.EventEnvelope{EventID: eventID, EventType: "index.retired", EventVersion: 1, Producer: "knowledge", SubjectID: input.DocumentID, Revision: int64(input.VisibilityRevision), OccurredAt: now.Format(time.RFC3339Nano), DataEpoch: op.DataEpoch, Payload: payloadRaw})
		try.Check(err)
	}
	err = tx.Commit()
	try.Map(err, storageError)
	cancel()
	err = CancelDocumentSideEffects(ctx, op, input.DocumentID)
	try.Check(err)
	return RetireDocumentIndexResult{Retired: count}, nil
}
