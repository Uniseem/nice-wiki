package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"
	"sync"

	"nice-wiki/libs/platform"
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

func (s *Store) Prompt(ctx context.Context, name string, version *int) (PromptVersion, error) {
	body, found := defaults[name]
	if !found {
		return PromptVersion{}, platform.NewError(platform.CodeNotFound, false, "提示词未登记")
	}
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
		if errors.Is(err, sql.ErrNoRows) {
			return PromptVersion{}, platform.NewError(platform.CodeNotFound, false, "提示词版本不存在")
		}
		if err != nil {
			return PromptVersion{}, err
		}
	}
	return result, nil
}

func PromptNames() []string {
	names := make([]string, 0, len(defaults))
	for name := range defaults {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (s *Store) DraftPrompt(ctx context.Context, name, body string) (PromptVersion, error) {
	if _, ok := defaults[name]; !ok || len(body) > 32000 || strings.TrimSpace(body) == "" {
		return PromptVersion{}, platform.NewError(platform.CodeValidation, false, "提示词名称或正文不合法")
	}
	result := PromptVersion{Name: name, Body: body, CreatedAt: platform.Now()}
	err := s.db.QueryRowContext(ctx, `INSERT INTO prompt_versions(name,version,body,created_at)
		SELECT ?,COALESCE(MAX(version),0)+1,?,? FROM prompt_versions WHERE name=? RETURNING version`,
		name, body, result.CreatedAt, name).Scan(&result.Version)
	return result, err
}

// ActivatePrompt 使用当前版本作并发比较。启用任一历史版本即为回滚。
func (s *Store) ActivatePrompt(ctx context.Context, name string, expected, version int) (PromptVersion, error) {
	selected, err := s.Prompt(ctx, name, &version)
	if err != nil {
		return PromptVersion{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PromptVersion{}, err
	}
	defer tx.Rollback()
	current := 0
	err = tx.QueryRowContext(ctx, "SELECT version FROM active_prompts WHERE name=?", name).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return PromptVersion{}, err
	}
	if current != expected {
		return PromptVersion{}, platform.NewError(platform.CodeVersionMismatch, false, "提示词已被另一次操作修改")
	}
	if version == 0 {
		_, err = tx.ExecContext(ctx, "DELETE FROM active_prompts WHERE name=?", name)
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO active_prompts(name,version) VALUES(?,?)
			ON CONFLICT(name) DO UPDATE SET version=excluded.version`, name, version)
	}
	if err != nil {
		return PromptVersion{}, err
	}
	selected.Active = true
	return selected, tx.Commit()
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
