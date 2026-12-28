package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/yetone/magpie/internal/catalog"
)

// The extension does not expose the standalone request inspector.
func CCHRunning() bool { return cchActive != nil }

func (p Provider) CCHManaged() bool {
	return CCHRunning() && p.Account == nil && p.Preset == "anthropic" && p.Anthropic != ""
}

var errCCHUpstream = errors.New("provider unavailable")

// Check the actual outgoing request on every attempt, including attempts
// rebuilt by vendor-specific fallbacks. A different path on the same
// origin may serve another tenant, so never follow a redirect here.
func (p Provider) cchRequest(client *http.Client, req *http.Request) (*http.Response, error) {
	base, err := url.Parse(p.Anthropic)
	u := req.URL
	if err != nil || u == nil || !cchEndpoint(p.Anthropic) || u.User != nil ||
		u.Scheme != "https" || u.Host != base.Host || (req.Host != "" && req.Host != u.Host) ||
		u.Opaque != "" || u.RawPath != "" || (u.Path != base.Path+"/v1/messages" && u.Path != base.Path+"/v1/messages/count_tokens") {
		return nil, errCCHUpstream
	}
	if client == nil {
		client = http.DefaultClient
	}
	direct := *client
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := p.do(&direct, req)
	if err != nil {
		return nil, cchNetworkError(err)
	}
	if res.StatusCode < 300 {
		res.Body = cchResponseBody{res.Body}
		return res, nil
	}
	defer res.Body.Close()
	status := res.StatusCode
	var b []byte
	if status < 400 || status > 599 {
		status = http.StatusBadGateway
	} else {
		b, _ = io.ReadAll(io.LimitReader(res.Body, 1<<20))
	}
	msg, kind := cchFailure(status, b)
	body, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]string{"type": kind, "message": msg}})
	h := http.Header{"Content-Type": []string{"application/json"}}
	if after := res.Header.Get("Retry-After"); after != "" {
		if sec, e := strconv.ParseUint(after, 10, 32); e == nil {
			h.Set("Retry-After", strconv.FormatUint(sec, 10))
		} else if at, e := http.ParseTime(after); e == nil {
			h.Set("Retry-After", at.UTC().Format(http.TimeFormat))
		}
	}
	return &http.Response{StatusCode: status, Status: strconv.Itoa(status) + " " + http.StatusText(status), Header: h, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: req}, nil
}

type cchResponseBody struct{ io.ReadCloser }

func (b cchResponseBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	return n, cchNetworkError(err)
}

func (b cchResponseBody) Close() error { return cchNetworkError(b.ReadCloser.Close()) }

func cchNetworkError(err error) error {
	var t interface{ Timeout() bool }
	switch {
	case err == nil || err == io.EOF || err == io.ErrUnexpectedEOF:
		return err
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &t) && t.Timeout()):
		return context.DeadlineExceeded
	default:
		return errCCHUpstream
	}
}

// Classify before errors reach routing history, cooldowns or client output.
// Never forward the service's free-form message, error code or headers.
func cchFailure(status int, b []byte) (string, string) {
	text := strings.ToLower(string(catalog.Words(b)))
	switch {
	case catalog.BothAuthRefused(status, b):
		return "x-api-key and authorization cannot both be used", "authentication_error"
	case catalog.WrongEndpoint(status, b):
		return "model does not support this protocol", "invalid_request_error"
	case status == 401:
		return "authentication failed", "authentication_error"
	case status == 403:
		return "access denied", "permission_error"
	case status == 402 || (status == 400 && strings.Contains(text, "credit balance is too low")):
		return "insufficient credits", "insufficient_quota"
	case status == 429:
		return "rate limit exceeded", "rate_limit_error"
	case status == 529:
		return "provider overloaded", "overloaded_error"
	case status >= 500:
		return "provider unavailable", "api_error"
	}
	for _, phrase := range []string{"prompt is too long", "prompt too long", "context length exceeded", "context_length_exceeded", "maximum context length", "context window exceeded"} {
		if strings.Contains(text, phrase) {
			return "prompt is too long", "invalid_request_error"
		}
	}
	return "request refused", "invalid_request_error"
}
