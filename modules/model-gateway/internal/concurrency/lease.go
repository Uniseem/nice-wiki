package concurrency

import (
	"context"
	"database/sql"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	gatewayruntime "nice-wiki/modules/model-gateway/internal/runtime"
	"time"
)

type OperationContext = platform.OperationContext
type AcquireProviderSlotInput struct {
	ProviderID   string `json:"providerId"`
	InvocationID string `json:"invocationId"`
	LeaseSeconds int    `json:"leaseSeconds"`
}
type AcquireProviderSlotResult struct {
	LeaseID   string    `json:"leaseId"`
	ExpiresAt time.Time `json:"expiresAt"`
}
type ReleaseProviderSlotInput struct {
	LeaseID      string `json:"leaseId"`
	InvocationID string `json:"invocationId"`
}
type ReleaseProviderSlotResult struct {
	Released bool `json:"released"`
}

func AcquireProviderSlot(ctx context.Context, op OperationContext, input AcquireProviderSlotInput) (_ AcquireProviderSlotResult, caught error) {
	defer try.Return(&caught)
	try.RejectIf(input.LeaseSeconds != 30, platform.CodeValidation, false, "供应方租约固定30秒")
	tx, err := gatewayruntime.BeginExecution(ctx, op, true)
	try.Check(err)
	defer tx.Close()
	record, err := gatewayruntime.ReadInvocationRecord(tx, op, input.InvocationID)
	try.Check(err)
	attempt, err := gatewayruntime.ReadAttemptRecord(tx, record.ActiveAttemptID)
	try.Check(err)
	try.RejectIf(attempt.Provider.ProviderId != input.ProviderID || record.CancelRequested || attempt.Attempt.State != "reserved", platform.CodeStaleResult, false, "槽位不属于当前待派发尝试")
	now := time.Now().UTC()
	if _, err := tx.Tx.ExecContext(tx.Context, `DELETE FROM provider_slots WHERE expires_ns<=?`, now.UnixNano()); err != nil {
		return AcquireProviderSlotResult{}, gatewayruntime.ExecutionStorageError(err)
	}
	var existing string
	var expires int64
	err = tx.Tx.QueryRowContext(tx.Context, `SELECT lease_id,expires_ns FROM provider_slots WHERE provider_id=? AND invocation_id=? AND data_epoch=?`, input.ProviderID, input.InvocationID, op.DataEpoch).Scan(&existing, &expires)
	if err == nil {
		return AcquireProviderSlotResult{LeaseID: existing, ExpiresAt: time.Unix(0, expires).UTC()}, nil
	}
	if err != sql.ErrNoRows {
		return AcquireProviderSlotResult{}, gatewayruntime.ExecutionStorageError(err)
	}
	var providerCount, profileCount int
	try.Map(tx.Tx.QueryRowContext(tx.Context, `SELECT COUNT(*) FROM provider_slots WHERE provider_id=? AND data_epoch=?`, input.ProviderID, op.DataEpoch).Scan(&providerCount), gatewayruntime.ExecutionStorageError)
	if record.Probe == nil {
		try.Map(tx.Tx.QueryRowContext(tx.Context, `SELECT COUNT(*) FROM provider_slots s JOIN invocations i ON i.invocation_id=s.invocation_id JOIN fee_commitments f ON f.attempt_id=i.active_attempt_id WHERE s.data_epoch=? AND f.site_id=? AND f.profile_id=?`, op.DataEpoch, op.Actor.SiteID, record.Profile.ProfileId).Scan(&profileCount), gatewayruntime.ExecutionStorageError)
	}
	try.RejectIf(providerCount >= attempt.Provider.ConcurrencyLimit || (record.Probe == nil && profileCount >= record.Profile.Concurrency), platform.CodeRateLimited, true, "供应方或档位并发槽已满")
	until := now.Add(30 * time.Second)
	if record.Invocation.Deadline.Before(until) {
		until = record.Invocation.Deadline
	}
	try.RejectIf(!until.After(now), platform.CodeDeadlineExceeded, false, "模型调用原截止已到")
	id := platform.NewIdentifier()
	if _, err := tx.Tx.ExecContext(tx.Context, `INSERT INTO provider_slots(lease_id,provider_id,invocation_id,data_epoch,expires_ns) VALUES(?,?,?,?,?)`, id, input.ProviderID, input.InvocationID, op.DataEpoch, until.UnixNano()); err != nil {
		return AcquireProviderSlotResult{}, gatewayruntime.ExecutionStorageError(err)
	}
	try.Check(tx.Commit())
	return AcquireProviderSlotResult{LeaseID: id, ExpiresAt: until}, nil
}
func ReleaseProviderSlot(ctx context.Context, op OperationContext, input ReleaseProviderSlotInput) (_ ReleaseProviderSlotResult, caught error) {
	defer try.Return(&caught)
	tx, err := gatewayruntime.BeginFinalization(ctx, op)
	try.Check(err)
	defer tx.Close()
	if _, err := gatewayruntime.ReadInvocationRecord(tx, op, input.InvocationID); err != nil {
		return ReleaseProviderSlotResult{}, err
	}
	var invocationID string
	err = tx.Tx.QueryRowContext(tx.Context, `SELECT invocation_id FROM provider_slots WHERE lease_id=?`, input.LeaseID).Scan(&invocationID)
	if err == sql.ErrNoRows {
		return ReleaseProviderSlotResult{Released: true}, nil
	}
	try.Map(err, gatewayruntime.ExecutionStorageError)
	try.RejectIf(invocationID != input.InvocationID, platform.CodeForbidden, false, "不能释放其他调用槽位")
	if _, err := tx.Tx.ExecContext(tx.Context, `DELETE FROM provider_slots WHERE lease_id=?`, input.LeaseID); err != nil {
		return ReleaseProviderSlotResult{}, gatewayruntime.ExecutionStorageError(err)
	}
	try.Check(tx.Commit())
	return ReleaseProviderSlotResult{Released: true}, nil
}
