package modelwire

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/c360studio/semengine/model"
)

const (
	// DefaultMaxRetries bounds transient provider retry attempts per call.
	DefaultMaxRetries = 2
	// DefaultRetryBaseDelay is the initial backoff before retrying a transient error.
	DefaultRetryBaseDelay = 200 * time.Millisecond
	// MaxResponseBytes caps a single HTTP completion response body.
	MaxResponseBytes = 8 << 20
)

// HTTPError is a non-2xx HTTP status returned by a model endpoint.
type HTTPError struct {
	StatusCode int
	Message    string
	Type       string
	Code       string
	RetryAfter time.Duration
}

// Error implements error.
func (e *HTTPError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("model endpoint HTTP %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("model endpoint HTTP %d", e.StatusCode)
}

// Retryable reports whether the HTTP status represents a transient condition
// worth retrying (429 or 5xx). Client errors such as 400, 401, 403, 404, and
// 422 are non-retryable.
func (e *HTTPError) Retryable() bool {
	return e.StatusCode == http.StatusTooManyRequests || e.StatusCode >= http.StatusInternalServerError
}

// IsRetryable reports whether err is a transient transport or provider error.
func IsRetryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.Retryable()
	}
	var decodeErr *DecodeError
	if errors.As(err, &decodeErr) {
		return false
	}
	return true
}

// DecodeError indicates the endpoint returned 200 OK with a malformed or empty
// chat-completion body.
type DecodeError struct {
	Err error
}

// Error implements error.
func (e *DecodeError) Error() string {
	return fmt.Sprintf("decode chat completion response: %v", e.Err)
}

// Unwrap returns the underlying error.
func (e *DecodeError) Unwrap() error { return e.Err }

// ClientOption configures a Client.
type ClientOption func(*Client)

// WithMaxRetries overrides the transient retry budget per ChatCompletion call.
func WithMaxRetries(n int) ClientOption {
	return func(c *Client) {
		if n >= 0 {
			c.maxRetries = n
		}
	}
}

// WithRetryBaseDelay overrides the initial backoff delay for transient retries.
func WithRetryBaseDelay(d time.Duration) ClientOption {
	return func(c *Client) {
		if d > 0 {
			c.retryBase = d
		}
	}
}

// WithDisableRedirects disables HTTP redirect following on this client so a
// 307/308 response never replays a POST body to a second route.
func WithDisableRedirects() ClientOption {
	return func(c *Client) {
		c.disableRedirects = true
	}
}

// AttemptRecord captures the outcome of one physical HTTP completion attempt.
type AttemptRecord struct {
	Attempt   int
	LatencyMS int64
	Response  *ChatCompletionResponse
	Err       error
}

// Client invokes an OpenAI-compatible /chat/completions endpoint using
// SemEngine's model.NewHTTPClient transport tuning.
type Client struct {
	endpoint         *model.ResolvedEndpoint
	cfg              *model.EndpointConfig
	httpClient       *http.Client
	maxRetries       int
	retryBase        time.Duration
	disableRedirects bool
}

// NewClient builds a Client from a resolved SemEngine endpoint and its config.
func NewClient(resolved *model.ResolvedEndpoint, cfg *model.EndpointConfig, opts ...ClientOption) (*Client, error) {
	if resolved == nil || strings.TrimSpace(resolved.URL) == "" {
		return nil, errors.New("modelwire: resolved endpoint with URL is required")
	}
	c := &Client{
		endpoint:   resolved,
		cfg:        cfg,
		httpClient: model.NewHTTPClient(model.HTTPClientOptionsFromEndpoint(cfg)),
		maxRetries: DefaultMaxRetries,
		retryBase:  DefaultRetryBaseDelay,
	}
	for _, opt := range opts {
		opt(c)
	}
	if c.disableRedirects {
		cloned := *c.httpClient
		cloned.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		c.httpClient = &cloned
	}
	return c, nil
}

// SingleAttemptNoRedirect returns a shallow copy of c with application retries
// and HTTP redirect following disabled while leaving c untouched for other callers.
func (c *Client) SingleAttemptNoRedirect() *Client {
	if c == nil {
		return nil
	}
	cp := *c
	cp.maxRetries = 0
	cp.disableRedirects = true
	if c.httpClient != nil {
		hc := *c.httpClient
		hc.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
		cp.httpClient = &hc
	}
	return &cp
}

// ChatCompletion sends req to /chat/completions, retrying only transient
// transport, 429, and 5xx errors up to the configured retry budget.
func (c *Client) ChatCompletion(ctx context.Context, req ChatCompletionRequest) (*ChatCompletionResponse, error) {
	prepared := c.prepareRequest(req)
	var lastErr error
	for attempt := 0; attempt <= c.maxRetries; attempt++ {
		if attempt > 0 {
			delay := c.retryDelay(attempt, lastErr)
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		start := time.Now()
		resp, err := c.doOnce(ctx, prepared)
		latencyMS := max(time.Since(start).Milliseconds(), 0)
		if req.OnAttempt != nil {
			req.OnAttempt(AttemptRecord{
				Attempt:   attempt + 1,
				LatencyMS: latencyMS,
				Response:  resp,
				Err:       err,
			})
		}
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if !IsRetryable(err) {
			return nil, err
		}
	}
	return nil, lastErr
}

func (c *Client) prepareRequest(req ChatCompletionRequest) ChatCompletionRequest {
	if req.Model == "" {
		req.Model = c.endpoint.Model
	}
	if c.cfg != nil {
		if req.MaxTokens == nil && c.cfg.MaxOutputTokens > 0 {
			maxOut := c.cfg.MaxOutputTokens
			req.MaxTokens = &maxOut
		}
		if req.ReasoningEffort == "" && c.cfg.ReasoningEffort != "" {
			req.ReasoningEffort = c.cfg.ReasoningEffort
		}
		if len(req.ChatTemplateKwargs) == 0 && len(c.cfg.Options) > 0 {
			req.ChatTemplateKwargs = maps.Clone(c.cfg.Options)
		}
	}
	req.Messages = NormalizeMessages(req.Messages)
	req.OnAttempt = nil
	return req
}

func (c *Client) retryDelay(attempt int, lastErr error) time.Duration {
	var httpErr *HTTPError
	if errors.As(lastErr, &httpErr) && httpErr.RetryAfter > 0 {
		return httpErr.RetryAfter
	}
	return c.retryBase * time.Duration(1<<(attempt-1))
}

func (c *Client) doOnce(ctx context.Context, req ChatCompletionRequest) (*ChatCompletionResponse, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, &DecodeError{Err: fmt.Errorf("marshal request: %w", err)}
	}
	url := strings.TrimRight(c.endpoint.URL, "/") + "/chat/completions"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, &DecodeError{Err: fmt.Errorf("build request: %w", err)}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.endpoint.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.endpoint.APIKey)
	}

	httpResp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer func() { _ = httpResp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(httpResp.Body, MaxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if len(respBytes) > MaxResponseBytes {
		return nil, &DecodeError{Err: fmt.Errorf("response exceeded %d bytes", MaxResponseBytes)}
	}

	if httpResp.StatusCode < http.StatusOK || httpResp.StatusCode >= http.StatusMultipleChoices {
		return nil, parseHTTPError(httpResp.StatusCode, httpResp.Header.Get("Retry-After"), respBytes)
	}

	return DecodeChatCompletionResponse(respBytes)
}

// DecodeChatCompletionResponse validates and decodes a raw /chat/completions
// JSON body under the same MaxResponseBytes bound and validation rules as doOnce.
func DecodeChatCompletionResponse(respBytes []byte) (*ChatCompletionResponse, error) {
	if len(respBytes) > MaxResponseBytes {
		return nil, &DecodeError{Err: fmt.Errorf("response exceeded %d bytes", MaxResponseBytes)}
	}
	var raw rawCompletionResponse
	if err := json.Unmarshal(respBytes, &raw); err != nil {
		return nil, &DecodeError{Err: err}
	}
	if len(raw.Choices) == 0 || raw.Choices[0].Message == nil {
		return nil, &DecodeError{Err: errors.New("response contained no completion choices")}
	}
	usage, usageErr := decodeUsage(raw.Usage)
	return &ChatCompletionResponse{
		ID:         raw.ID,
		Object:     raw.Object,
		Created:    raw.Created,
		Model:      raw.Model,
		Choices:    raw.Choices,
		Usage:      usage,
		UsageError: usageErr,
		RawJSON:    respBytes,
	}, nil
}

type rawCompletionResponse struct {
	ID      string          `json:"id,omitempty"`
	Object  string          `json:"object,omitempty"`
	Created int64           `json:"created,omitempty"`
	Model   string          `json:"model,omitempty"`
	Choices []Choice        `json:"choices"`
	Usage   json.RawMessage `json:"usage,omitempty"`
}

func decodeUsage(raw json.RawMessage) (*Usage, string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, ""
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &fields); err != nil || fields == nil {
		return nil, "provider returned malformed usage object"
	}
	prompt, hasPrompt, err := parseUsageField(fields, "prompt_tokens")
	if err != nil {
		return nil, err.Error()
	}
	completion, hasCompletion, err := parseUsageField(fields, "completion_tokens")
	if err != nil {
		return nil, err.Error()
	}
	total, hasTotal, err := parseUsageField(fields, "total_tokens")
	if err != nil {
		return nil, err.Error()
	}
	if hasTotal && (prompt > total || completion > total-prompt) {
		return nil, fmt.Sprintf("provider returned inconsistent token usage (prompt=%d completion=%d total=%d)",
			prompt, completion, total)
	}
	if !hasPrompt && !hasCompletion && !hasTotal {
		return nil, ""
	}
	return &Usage{
		PromptTokens:     prompt,
		CompletionTokens: completion,
		TotalTokens:      total,
	}, ""
}

func parseUsageField(fields map[string]json.RawMessage, name string) (int, bool, error) {
	raw, ok := fields[name]
	if !ok {
		return 0, false, nil
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] == '+' {
		return 0, true, fmt.Errorf("provider returned invalid usage counter %s", name)
	}
	v, err := strconv.ParseInt(string(trimmed), 10, 0)
	if err != nil {
		return 0, true, fmt.Errorf("provider returned non-integer usage counter %s", name)
	}
	if v < 0 {
		return 0, true, fmt.Errorf("provider returned negative usage counter %s", name)
	}
	return int(v), true, nil
}

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Message string `json:"message"`
	Type    string `json:"type,omitempty"`
	Code    string `json:"code,omitempty"`
}

func parseHTTPError(status int, retryAfterHeader string, body []byte) *HTTPError {
	httpErr := &HTTPError{StatusCode: status}
	if retryAfterHeader != "" {
		if secs, err := strconv.Atoi(strings.TrimSpace(retryAfterHeader)); err == nil && secs > 0 {
			httpErr.RetryAfter = time.Duration(secs) * time.Second
		}
	}
	var env errorEnvelope
	if err := json.Unmarshal(body, &env); err == nil && env.Error.Message != "" {
		httpErr.Message = env.Error.Message
		httpErr.Type = env.Error.Type
		httpErr.Code = env.Error.Code
		return httpErr
	}
	httpErr.Message = strings.TrimSpace(string(body))
	return httpErr
}
