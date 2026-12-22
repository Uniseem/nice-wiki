package pisandbox

import (
	"encoding/json"

	"github.com/sky-valley/pi/ai"

	"nice-wiki/libs/platform"
)

// toGateway 把 pi 的请求消息转成网关消息；系统提示已由 CollapseSystemMessages 合成一条完整文本。
func toGateway(messages []ai.Message) []platform.GatewayMessage {
	result := make([]platform.GatewayMessage, 0, len(messages))
	for _, message := range messages {
		switch value := message.(type) {
		case ai.SystemMessage:
			if text := ai.GetSystemMessageText(value); text != "" {
				result = append(result, platform.GatewayMessage{Role: "system", Content: text})
			}
		case *ai.SystemMessage:
			if text := ai.GetSystemMessageText(*value); text != "" {
				result = append(result, platform.GatewayMessage{Role: "system", Content: text})
			}
		case ai.UserMessage:
			result = append(result, platform.GatewayMessage{Role: "user", Content: ai.ContentText(value.Content, "")})
		case *ai.AssistantMessage:
			result = append(result, assistantToGateway(value))
		case ai.AssistantMessage:
			result = append(result, assistantToGateway(&value))
		case ai.ToolResultMessage:
			result = append(result, platform.GatewayMessage{Role: "tool", ToolCallID: value.ToolCallID, Content: ai.ContentText(value.Content, "")})
		}
	}
	return result
}

func assistantToGateway(message *ai.AssistantMessage) platform.GatewayMessage {
	item := platform.GatewayMessage{Role: "assistant"}
	for _, content := range message.Content {
		switch part := content.(type) {
		case ai.TextContent:
			item.Content += part.Text
		case ai.ToolCall:
			arguments, _ := json.Marshal(part.Arguments)
			item.ToolCalls = append(item.ToolCalls, platform.GatewayToolCall{ID: part.ID, Name: part.Name, Arguments: string(arguments), Signature: part.ThoughtSignature})
		}
	}
	return item
}

// fromOutput 把网关返回的一次模型输出写成 pi 的助手消息。
func fromOutput(message *ai.AssistantMessage, output platform.ModelOutput) {
	if output.Text != nil && *output.Text != "" {
		message.Content = append(message.Content, ai.TextContent{Text: *output.Text})
	}
	for _, call := range output.ToolCalls {
		arguments := map[string]any{}
		parsed := ai.ToolCall{ID: call.ID, Name: call.Name, Arguments: arguments, ThoughtSignature: call.Signature}
		if json.Unmarshal([]byte(call.Arguments), &arguments) != nil {
			parsed.ArgumentsError = "参数不是 JSON 对象"
		}
		message.Content = append(message.Content, parsed)
	}
	if output.Usage != nil && output.Usage.InputTokens != nil && output.Usage.OutputTokens != nil {
		message.Usage = ai.Usage{Input: *output.Usage.InputTokens, Output: *output.Usage.OutputTokens}
	}
	switch {
	case len(output.ToolCalls) > 0:
		message.StopReason = ai.StopToolUse
	case output.FinishReason == "length":
		message.StopReason = ai.StopLength
	default:
		message.StopReason = ai.StopStop
	}
}
