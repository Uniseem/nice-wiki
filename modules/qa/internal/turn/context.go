package turn

import (
	"context"
	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
	"nice-wiki/modules/qa/internal/gen"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
)

type OperationContext = platform.OperationContext
type ResolveTurnContextInput struct {
	TurnID   string `json:"turnId"`
	Language string `json:"language"`
	LeaseID  string `json:"leaseId"`
}
type ResolveTurnContextResult struct {
	Memory      qaruntime.MemoryContext `json:"memory"`
	Policy      gen.TypesQaPolicy       `json:"policy"`
	ContextHash string                  `json:"contextHash"`
}

func ResolveTurnContext(ctx context.Context, op OperationContext, input ResolveTurnContextInput) (_ ResolveTurnContextResult, caught error) {
	defer try.Return(&caught)
	read := try.Value(qaruntime.BeginRead(ctx, op))
	record, err := qaruntime.ReadTurn(read, op, input.TurnID, false)
	if err != nil {
		read.Close()
		return ResolveTurnContextResult{}, err
	}
	conversation, err := qaruntime.ReadConversation(read, op, record.Turn.ConversationId, false)
	if err != nil {
		read.Close()
		return ResolveTurnContextResult{}, err
	}
	policy, err := qaruntime.ReadPolicy(read)
	read.Close()
	try.Check(err)
	try.RejectIf(record.Turn.RootOperationId != op.RootOperationID || input.Language != conversation.Language, platform.CodeForbidden, false, "轮次根任务或回答语言不匹配")
	try.Check(qaruntime.CheckTurnLease(record, input.LeaseID))
	// 旧轮次沿用已登记的版本标识，多轮历史由问答自身维护。
	memory := qaruntime.MemoryContext{TaskID: "qa.answer", Language: input.Language, VersionHash: record.MemoryHash}
	if memory.VersionHash == "" {
		memory.VersionHash = platform.HashBytes([]byte("published-documents"))
	}
	raw, _ := platform.CanonicalJSON(struct {
		Epoch      string
		Policy     gen.TypesQaPolicy
		MemoryHash string
	}{op.DataEpoch, policy, memory.VersionHash})
	hash := platform.HashBytes(raw)
	tx, err := qaruntime.BeginWrite(ctx, op)
	try.Check(err)
	defer tx.Close()
	current, err := qaruntime.ReadTurn(tx, op, input.TurnID, false)
	try.Check(err)
	activePolicy, err := qaruntime.ReadPolicy(tx)
	try.Check(err)
	try.RejectIf(activePolicy.Version != policy.Version, platform.CodeStaleResult, false, "问答上下文读取期间策略已变化")
	try.Check(qaruntime.CheckTurnLease(current, input.LeaseID))
	try.RejectIf(current.MemoryHash != "" && (current.MemoryHash != memory.VersionHash || current.Turn.ContextHash != hash), platform.CodeStaleResult, false, "该轮已经固定了其他上下文版本")
	current.MemoryHash = memory.VersionHash
	current.Turn.ContextHash = hash
	try.Check(qaruntime.SaveTurn(tx, current))
	try.Check(tx.Commit())
	return ResolveTurnContextResult{Memory: memory, Policy: policy, ContextHash: hash}, nil
}
