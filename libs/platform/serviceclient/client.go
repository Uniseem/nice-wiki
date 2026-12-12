// Package serviceclient 为各域生成的客户端统一处理签名、响应和事件流。
package serviceclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"nice-wiki/libs/platform"
	"nice-wiki/libs/platform/serviceauth"
)

type Client struct {
	base   string
	client *http.Client
}

func New(name, baseURL, issuer string, key platform.SigningKey) *Client {
	return &Client{
		base: strings.TrimRight(baseURL, "/"),
		client: &http.Client{
			Transport:     serviceauth.SigningTransport(issuer, name, key, nil),
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// Query 按调用顺序合并同名参数，填充默认值时不修改调用者传入的值。
func Query(queries []url.Values) url.Values {
	query := url.Values{}
	for _, values := range queries {
		for key, entries := range values {
			query[key] = append(query[key], entries...)
		}
	}
	return query
}

func WithQuery(path string, query url.Values) string {
	if encoded := query.Encode(); encoded != "" {
		return path + "?" + encoded
	}
	return path
}

func (c *Client) request(ctx context.Context, method, path, accept string, body any, key, lastID string) (*http.Response, error) {
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, platform.NewError(platform.CodeValidation, false, "请求体编码失败")
		}
		payload = bytes.NewReader(raw)
	}
	binary := accept == "application/octet-stream"
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, payload)
	if err != nil {
		if binary {
			return nil, platform.NewError(platform.CodeValidation, false, "受控字节请求构造失败")
		}
		return nil, platform.NewError(platform.CodeValidation, false, "请求构造失败")
	}
	req.Header.Set("Accept", accept)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		if binary {
			return nil, platform.NormalizeIOError(err, platform.CodeDependencyUnavailable, true, "受控字节拥有者不可达")
		}
		return nil, platform.NewError(platform.CodeDependencyUnavailable, true, "生产方服务不可达")
	}
	if resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	var reader io.Reader = resp.Body
	if binary {
		reader = io.LimitReader(reader, 1<<20)
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		if binary {
			return nil, platform.NewError(platform.CodeDependencyUnavailable, true, "受控字节失败响应不可读")
		}
		return nil, platform.NewError(platform.CodeInternal, true, "读取响应失败")
	}
	var problem platform.Problem
	_ = json.Unmarshal(raw, &problem)
	code := problem.Code
	if _, ok := platform.ProblemHTTPStatus[code]; !ok {
		code = platform.CodeInternal
	}
	return nil, platform.NewError(code, problem.Retryable || code == platform.CodeDependencyUnavailable, "%s", problem.Detail)
}

// 合同要求幂等键的操作在构造请求前拒绝空键。
func (c *Client) idempotentJSON(ctx context.Context, method, path string, body any, key string) (json.RawMessage, error) {
	if key == "" {
		return nil, platform.NewError(platform.CodeValidation, false, "缺少幂等键")
	}
	return c.JSON(ctx, method, path, body, key)
}

func (c *Client) JSON(ctx context.Context, method, path string, body any, key string) (json.RawMessage, error) {
	resp, err := c.request(ctx, method, path, "application/json", body, key, "")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, platform.NewError(platform.CodeInternal, true, "读取响应失败")
	}
	return raw, nil
}

// Binary 由调用方有界读取、核对摘要并关闭响应体。
func (c *Client) Binary(ctx context.Context, method, path string, body any, key string) (*http.Response, error) {
	return c.request(ctx, method, path, "application/octet-stream", body, key, "")
}

func (c *Client) stream(ctx context.Context, method, path, lastID string) (*sseReader, error) {
	resp, err := c.request(ctx, method, path, "text/event-stream", nil, "", lastID)
	if err != nil {
		return nil, err
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64<<10), maxSSEFrameBytes+1024)
	return &sseReader{scanner: scanner, resp: resp}, nil
}

// SSE data总界与默认内部HTTP载荷预算一致，不能被多data行绕过。
const maxSSEFrameBytes = 16 << 20

// sseReader 按SSE帧逐条读取；data行原文由适配层解析。
type sseReader struct {
	scanner   *bufio.Scanner
	resp      *http.Response
	lastID    string
	lastEvent string
}

// next 返回下一帧的id与data；流结束返回io.EOF。
func (s *sseReader) next(ctx context.Context) (string, []byte, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	var id string
	event := "message"
	var data []byte
	dataSeen := false
	for s.scanner.Scan() {
		line := s.scanner.Text()
		switch {
		case line == "":
			if dataSeen {
				if id != "" {
					s.lastID = id
				}
				s.lastEvent = event
				return id, data, nil
			}
			id = ""
			event = "message"
		case strings.HasPrefix(line, ":"):
			// 心跳或注释，不作为业务进度。
		case strings.HasPrefix(line, "id:"):
			id = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimPrefix(strings.TrimPrefix(line, "event:"), " ")
			if event == "" {
				event = "message"
			}
		case strings.HasPrefix(line, "data:"):
			value := strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " ")
			separator := 0
			if dataSeen {
				separator = 1
			}
			if len(data)+separator+len(value) > maxSSEFrameBytes {
				return "", nil, platform.NewError(platform.CodeBudgetExceeded, false, "事件帧超过载荷上限")
			}
			if dataSeen {
				data = append(data, '\n')
			}
			data = append(data, []byte(value)...)
			dataSeen = true
		}
	}
	if err := s.scanner.Err(); err != nil {
		return "", nil, err
	}
	return "", nil, io.EOF
}

// eventEnvelopeStream 把jobs事件SSE适配为platform.EventStream。
type eventEnvelopeStream struct{ r *sseReader }

func (s eventEnvelopeStream) Next(ctx context.Context) (platform.EventEnvelope, error) {
	_, data, err := s.r.next(ctx)
	if err != nil {
		return platform.EventEnvelope{}, err
	}
	var envelope platform.EventEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return platform.EventEnvelope{}, platform.NewError(platform.CodeUnsupportedSchema, false, "事件信封不合法")
	}
	return envelope, nil
}

func (s eventEnvelopeStream) LastID() string { return s.r.lastID }

func (s eventEnvelopeStream) Close() error { return s.r.resp.Body.Close() }

// modelEventStream 把网关事件SSE适配为platform.ModelEventStream。
type modelEventStream struct{ r *sseReader }

// NextRaw把原始JSON交给平台适配器按生产方schema校验，避免先解码丢弃未知字段。
func (s modelEventStream) NextRaw(ctx context.Context) (json.RawMessage, error) {
	_, raw, err := s.r.next(ctx)
	return json.RawMessage(raw), err
}

func (s modelEventStream) Next(ctx context.Context) (platform.StreamEvent, error) {
	_, data, err := s.r.next(ctx)
	if err != nil {
		return platform.StreamEvent{}, err
	}
	var event platform.StreamEvent
	if err := json.Unmarshal(data, &event); err != nil {
		return platform.StreamEvent{}, platform.NewError(platform.CodeUnsupportedSchema, false, "网关事件不合法")
	}
	return event, nil
}

func (s modelEventStream) LastID() string { return s.r.lastID }

func (s modelEventStream) Close() error { return s.r.resp.Body.Close() }

// jsonEventStream保留OpenAPI登记的业务JSON帧，不套事件信封。
type jsonEventStream struct{ r *sseReader }

func (s jsonEventStream) Next(ctx context.Context) (platform.SSEFrame, error) {
	_, data, err := s.r.next(ctx)
	if err != nil {
		return platform.SSEFrame{}, err
	}
	if !json.Valid(data) {
		return platform.SSEFrame{}, platform.NewError(platform.CodeUnsupportedSchema, false, "JSON事件帧不合法")
	}
	return platform.SSEFrame{ID: s.r.lastID, Event: s.r.lastEvent, Data: json.RawMessage(data)}, nil
}

func (s jsonEventStream) Close() error { return s.r.resp.Body.Close() }

func (c *Client) Events(ctx context.Context, method, path, lastID string) (platform.EventStream, error) {
	reader, err := c.stream(ctx, method, path, lastID)
	if err != nil {
		return nil, err
	}
	return eventEnvelopeStream{reader}, nil
}

func (c *Client) ModelEvents(ctx context.Context, method, path, lastID string) (platform.ModelEventStream, error) {
	reader, err := c.stream(ctx, method, path, lastID)
	if err != nil {
		return nil, err
	}
	return modelEventStream{reader}, nil
}

func (c *Client) JSONEvents(ctx context.Context, method, path, lastID string) (platform.JSONEventStream, error) {
	reader, err := c.stream(ctx, method, path, lastID)
	if err != nil {
		return nil, err
	}
	return jsonEventStream{reader}, nil
}
