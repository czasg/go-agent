package openai

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"

	"github.com/czasg/go-agent"
)

// chat/completions 与 responses 两个客户端共用这套 HTTP 管道，
// 两边只在 URL 路径与 body 上不同。

const maxScanToken = 4 << 20

func newScanner(r io.Reader) *bufio.Scanner {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxScanToken)
	return sc
}

func newRequest(ctx context.Context, cfg Config, path string, body []byte) (*http.Request, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, cfg.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if cfg.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	if cfg.OrgID != "" {
		httpReq.Header.Set("OpenAI-Organization", cfg.OrgID)
	}
	for k, v := range cfg.Headers {
		httpReq.Header.Set(k, v)
	}
	return httpReq, nil
}

// postJSON 发一次非流式请求并返回原始 body；状态码 >=300 转成 *ga.APIError。
func postJSON(hc *http.Client, req *http.Request) ([]byte, error) {
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, &ga.APIError{Provider: "openai", Status: resp.StatusCode, Message: truncate(string(data), 600)}
	}
	return data, nil
}

// openStream 发一次流式请求，成功时返回响应体与按 SSE 分行的 scanner。
func openStream(hc *http.Client, req *http.Request) (io.ReadCloser, *bufio.Scanner, error) {
	req.Header.Set("Accept", "text/event-stream")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return nil, nil, &ga.APIError{Provider: "openai", Status: resp.StatusCode, Message: truncate(string(data), 600)}
	}
	return resp.Body, newScanner(resp.Body), nil
}
