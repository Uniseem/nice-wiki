package answer

import (
	"context"
	"encoding/json"
	"strings"

	"nice-wiki/libs/platform"
	qaruntime "nice-wiki/modules/qa/internal/runtime"
)

// TranslateQuestion 用问答模型将本轮提问译成站点基准语言。对话仍保存访客原话。
func TranslateQuestion(ctx context.Context, op OperationContext, question string) (string, error) {
	runtime, err := qaruntime.FromContext(ctx)
	if err != nil {
		return "", err
	}
	if runtime.BaseLanguage == "" {
		return "", platform.NewError(platform.CodeDependencyUnavailable, false, "站点基准语言不可用")
	}
	const task = "qa.translate-question"
	profile, err := qaruntime.ResolveTaskProfile(ctx, op, task)
	if err != nil {
		return "", err
	}
	payload, _ := json.Marshal(map[string]string{"question": question})
	instruction := "任务：翻译访客提问。读取输入 JSON 的 question 字段，完整译为语言代码 " + runtime.BaseLanguage + " 对应的语言。" +
		"目标语言中的文字原样保留，保留提问意图、产品名、代码、配置键、版本、数字、否定、条件和代词指代。" +
		"把译文放在 question 字段，返回单个 JSON 对象。"
	for _, attempt := range []struct{ key, prompt string }{
		{"answer.translate-question", instruction},
		{"answer.translate-question.correction", instruction + ` 按此结构纠正输出格式 {"question":"完整译文"}。`},
	} {
		outcome, err := qaruntime.InvokeModel(ctx, op, qaruntime.InvokeModelInput{Request: platform.CreateInvocationInput{
			TaskID: task, ProfileID: platform.Identifier(profile), Capability: platform.CapabilityChat,
			Messages:            []platform.GatewayMessage{{Role: "system", Content: attempt.prompt}, {Role: "user", Content: string(payload)}},
			MaximumOutputTokens: 1500, IDempotencyKey: attempt.key,
		}})
		if err != nil {
			return "", err
		}
		text, err := qaruntime.ModelText(outcome)
		if err != nil {
			return "", err
		}
		text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(text), "```json"), "```"))
		var translated struct {
			Question string `json:"question"`
		}
		if json.Unmarshal([]byte(text), &translated) == nil && strings.TrimSpace(translated.Question) != "" {
			return translated.Question, nil
		}
	}
	return "", platform.NewError(platform.CodeUnsupportedSchema, false, "提问翻译缺少有效结果")
}
