package history

import (
	"context"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/piagent"
	"nice-wiki/libs/platform/try"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
)

// Compact 照 pi 的自动压缩：从最新一轮往前数，凑够 keepTokens 的轮次原样保留，更早的轮次连同旧摘要交给回答模型
// 写成一份新摘要，存进会话的 summary，summary_until 指到第一条保留消息。之后的轮次只读摘要和它之后的消息。
// 至少保留最近一轮；没有可压的轮次时什么都不做。
func Compact(ctx context.Context, op platform.OperationContext, conversation Conversation, task, profile string, keepTokens int) (_ Conversation, caught error) {
	defer try.Return(&caught)
	type round struct {
		turnID   string
		ordinal  int
		messages []platform.GatewayMessage
	}
	var rounds []round
	for _, message := range conversation.Messages {
		if len(rounds) == 0 || rounds[len(rounds)-1].turnID != string(message.TurnId) {
			rounds = append(rounds, round{turnID: string(message.TurnId), ordinal: message.Ordinal})
		}
	}
	// 每轮单独重放成网关消息（与 ForGateway 同一规则），按轮估算大小、整轮切开。
	for index := range rounds {
		part := Conversation{ModelTexts: conversation.ModelTexts, AgentTurns: conversation.AgentTurns}
		for _, message := range conversation.Messages {
			if string(message.TurnId) == rounds[index].turnID {
				part.Messages = append(part.Messages, message)
			}
		}
		rounds[index].messages = part.ForGateway()
	}
	// cut 之前的轮次写进摘要：从最新一轮往前累计，累计到 keepTokens 为止（pi 的 findCutPoint），至少留一轮。
	cut, kept := len(rounds), 0
	for cut > 0 {
		size := piagent.EstimateTokens(rounds[cut-1].messages)
		if kept > 0 && kept+size > keepTokens {
			break
		}
		kept += size
		cut--
	}
	if cut <= 0 {
		return conversation, nil
	}
	var older []platform.GatewayMessage
	for _, item := range rounds[:cut] {
		older = append(older, item.messages...)
	}
	outcome := try.Value(qaruntime.InvokeModel(ctx, op, qaruntime.InvokeModelInput{Request: platform.CreateInvocationInput{
		TaskID: task, ProfileID: platform.Identifier(profile), Capability: platform.CapabilityChat,
		Messages: piagent.SummaryRequest(older, conversation.Summary), MaximumOutputTokens: 4000,
		IDempotencyKey: "history.compact." + platform.HashBytes([]byte(conversation.ID+":"+rounds[cut].turnID)),
	}}))
	summary := strings.TrimSpace(try.Value(qaruntime.ModelText(outcome)))
	try.RejectIf(summary == "", platform.CodeDependencyUnavailable, false, "对话摘要为空")
	until := rounds[cut].ordinal
	tx := try.Value(qaruntime.BeginWrite(ctx, op))
	defer tx.Close()
	result, err := tx.Tx.ExecContext(tx.Context, `UPDATE conversations SET summary=?,summary_hash=?,summary_until=? WHERE conversation_id=? AND summary_until=?`,
		summary, platform.HashBytes([]byte(summary)), until, conversation.ID, conversation.SummaryUntil)
	try.Map(err, qaruntime.StorageError)
	changed, _ := result.RowsAffected()
	try.RejectIf(changed != 1, platform.CodeConflict, true, "会话摘要已被并发更新")
	try.Check(tx.Commit())
	conversation.Summary, conversation.SummaryHash, conversation.SummaryUntil = summary, platform.HashBytes([]byte(summary)), until
	keptMessages := conversation.Messages[:0:0]
	for _, message := range conversation.Messages {
		if message.Ordinal >= until {
			keptMessages = append(keptMessages, message)
		}
	}
	conversation.Messages = keptMessages
	return conversation, nil
}
