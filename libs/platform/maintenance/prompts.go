package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/try"
)

// defaults 仅由各模块装配时注册；版本零是随程序交付的初始提示词。
var defaults = map[string]string{}

func RegisterPrompt(name, body string) string {
	defaults[name] = body
	return name
}

type PromptVersion struct {
	Name      string `json:"name"`
	Version   int    `json:"version"`
	Body      string `json:"body"`
	CreatedAt string `json:"createdAt,omitempty"`
	Active    bool   `json:"active"`
}

func (s *Store) Prompt(ctx context.Context, name string, version *int) (_ PromptVersion, caught error) {
	defer try.Return(&caught)
	body, found := defaults[name]
	try.RejectIf(!found, platform.CodeNotFound, false, "提示词未登记")
	active := 0
	err := s.db.QueryRowContext(ctx, "SELECT version FROM active_prompts WHERE name=?", name).Scan(&active)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return PromptVersion{}, err
	}
	selected := active
	if version != nil {
		selected = *version
	}
	result := PromptVersion{Name: name, Version: selected, Body: body, Active: active == selected}
	if selected != 0 {
		err = s.db.QueryRowContext(ctx, "SELECT body,created_at FROM prompt_versions WHERE name=? AND version=?", name, selected).Scan(&result.Body, &result.CreatedAt)
		try.RejectIf(errors.Is(err, sql.ErrNoRows), platform.CodeNotFound, false, "提示词版本不存在")
		try.Check(err)
	}
	return result, nil
}

type promptRunKey struct{}

type promptRun struct {
	mu      sync.Mutex
	prompts map[string]PromptVersion
}

// WithPromptRun 在一次执行内固定各提示词版本，故障发生时把版本写进信箱。
func WithPromptRun(ctx context.Context) context.Context {
	return context.WithValue(ctx, promptRunKey{}, &promptRun{prompts: map[string]PromptVersion{}})
}

func UsePrompt(ctx context.Context, name string) (PromptVersion, error) {
	run, _ := ctx.Value(promptRunKey{}).(*promptRun)
	if run != nil {
		run.mu.Lock()
		defer run.mu.Unlock()
		if existing, ok := run.prompts[name]; ok {
			return existing, nil
		}
	}
	prompt := PromptVersion{Name: name, Body: defaults[name], Active: true}
	if store := installed.Load(); store != nil {
		var err error
		prompt, err = store.Prompt(ctx, name, nil)
		if err != nil {
			return PromptVersion{}, err
		}
	}
	if run != nil {
		run.prompts[name] = prompt
	}
	return prompt, nil
}

func PromptVersions(ctx context.Context) map[string][]int {
	run, _ := ctx.Value(promptRunKey{}).(*promptRun)
	if run == nil {
		return nil
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	result := make(map[string][]int, len(run.prompts))
	for name, prompt := range run.prompts {
		result[name] = []int{prompt.Version}
	}
	return result
}

func Render(body string, values ...string) string {
	return strings.NewReplacer(values...).Replace(body)
}
