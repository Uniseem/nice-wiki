// Package pageindex 调用内嵌的开源 PageIndex（VectifyAI/PageIndex，MIT）为一篇 Markdown 建章节树。
//
// PageIndex 自己用 LiteLLM 发 OpenAI 兼容请求。这里为每次建树开一个只监听 127.0.0.1、
// 带一次性令牌的兼容入口，把请求交给调用方的 Complete（由调用方经模型网关执行），
// 所以 PageIndex 进程拿不到任何供应方地址或密钥。
package pageindex

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Node 是 PageIndex 章节树里的一个节点（md_to_tree 的输出字段）。
type Node struct {
	Title         string `json:"title"`
	NodeID        string `json:"node_id"`
	LineNum       int    `json:"line_num"`
	Summary       string `json:"summary,omitempty"`
	PrefixSummary string `json:"prefix_summary,omitempty"`
	Text          string `json:"text,omitempty"`
	Nodes         []Node `json:"nodes,omitempty"`
}

// Tree 是 md_to_tree 的结果。
type Tree struct {
	DocName   string `json:"doc_name"`
	LineCount int    `json:"line_count"`
	Structure []Node `json:"structure"`
}

// Complete 用一条用户提示调用知识库模型，返回模型文字。
type Complete func(ctx context.Context, prompt string) (string, error)

// Options 是一次建树的输入。
type Options struct {
	Runtime       string // 解好的运行时目录：python/bin/python3 与 pageindex_worker.py
	Markdown      string
	Summary       bool // 是否让模型写章节摘要；为假时不调用模型
	SummaryTokens int  // 短于这个词元数的章节直接用原文当摘要
	Complete      Complete
}

// ErrUnavailable 表示发布文件没有内嵌 PageIndex 运行时（开发构建）。
var ErrUnavailable = errors.New("PageIndex 运行时未装配")

// Build 运行 PageIndex 建树。
func Build(ctx context.Context, options Options) (Tree, error) {
	python := filepath.Join(options.Runtime, "python", "bin", "python3")
	worker := filepath.Join(options.Runtime, "pageindex_worker.py")
	if options.Runtime == "" {
		return Tree{}, ErrUnavailable
	}
	if _, err := os.Stat(worker); err != nil {
		return Tree{}, ErrUnavailable
	}
	env := []string{"PATH=" + filepath.Dir(python), "HOME=" + os.TempDir(), "PYTHONNOUSERSITE=1", "PYTHONDONTWRITEBYTECODE=1", "LITELLM_LOCAL_MODEL_COST_MAP=True", "LITELLM_LOG=ERROR"}
	if options.Summary {
		bridge, err := startBridge(ctx, options.Complete)
		if err != nil {
			return Tree{}, err
		}
		defer bridge.close()
		env = append(env, "OPENAI_BASE_URL="+bridge.url, "OPENAI_API_KEY="+bridge.token)
	}
	request, _ := json.Marshal(map[string]any{"markdown": options.Markdown, "summary": options.Summary, "summaryTokens": max(options.SummaryTokens, 1)})
	command := exec.CommandContext(ctx, python, "-I", worker)
	command.Env = env
	command.Dir = os.TempDir()
	command.Stdin = bytes.NewReader(request)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		return Tree{}, fmt.Errorf("PageIndex 建树失败：%s", lastLine(stderr.String(), err))
	}
	var tree Tree
	if err := json.Unmarshal(stdout.Bytes(), &tree); err != nil {
		return Tree{}, errors.New("PageIndex 输出不是约定的 JSON")
	}
	return tree, nil
}

func lastLine(text string, fallback error) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return fallback.Error()
}

type bridge struct {
	server *http.Server
	url    string
	token  string
}

// startBridge 开一个只给本次 PageIndex 进程用的 /v1/chat/completions 入口。
func startBridge(ctx context.Context, complete Complete) (*bridge, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	secret := make([]byte, 24)
	_, _ = rand.Read(secret)
	b := &bridge{url: "http://" + listener.Addr().String() + "/v1", token: hex.EncodeToString(secret)}
	b.server = &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+b.token)) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var input struct {
			Model    string `json:"model"`
			Messages []struct {
				Content any `json:"content"`
			} `json:"messages"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&input) != nil || len(input.Messages) == 0 {
			writeError(w, http.StatusBadRequest, "请求不是约定的对话格式")
			return
		}
		var prompt strings.Builder
		for _, message := range input.Messages {
			if text, ok := message.Content.(string); ok {
				prompt.WriteString(text)
				prompt.WriteString("\n")
			}
		}
		text, err := complete(ctx, strings.TrimSpace(prompt.String()))
		if err != nil {
			// 401/403/404 让 PageIndex 立即放弃，不做无意义的重试。
			writeError(w, http.StatusForbidden, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id": "nice-wiki", "object": "chat.completion", "created": time.Now().Unix(), "model": input.Model,
			"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": text}}},
			"usage":   map[string]any{"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0},
		})
	})}
	go func() { _ = b.server.Serve(listener) }()
	return b, nil
}

func (b *bridge) close() { _ = b.server.Close() }

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"message": message, "type": "nice_wiki_error"}})
}
