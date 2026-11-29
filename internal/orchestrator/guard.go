package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	DefaultMaxResponseBytes = 64 * 1024 // 64KB
	DefaultTimeout          = 30 * time.Second
)

type Guard struct {
	MaxResponseBytes int
	Timeout          time.Duration
}

func NewGuard() *Guard {
	return &Guard{
		MaxResponseBytes: DefaultMaxResponseBytes,
		Timeout:          DefaultTimeout,
	}
}

// Sanitize bounds a tool result's size and repairs its encoding; the result
// reaches the model as a tool message, which the rules call data.
func (g *Guard) Sanitize(result ToolResult) ToolResult {
	result.Content = g.truncate(result.Content)
	result.Error = g.truncate(result.Error)
	if g.MaxResponseBytes > 0 && len(result.StructuredContent) > g.MaxResponseBytes {
		if result.Error == "" {
			result.Error = fmt.Sprintf("structured content of %d bytes exceeds the %d byte limit set by orchestrator.max_response_bytes", len(result.StructuredContent), g.MaxResponseBytes)
		}
		result.StructuredContent = ""
	}
	// Plugin responses can contain invalid UTF-8 from external sources.
	// gRPC proto marshaling rejects any string field with invalid UTF-8,
	// so replace bad sequences with the Unicode replacement character.
	result.Content = toValidUTF8(result.Content)
	result.StructuredContent = toValidUTF8(result.StructuredContent)
	result.Error = toValidUTF8(result.Error)
	return result
}

// toValidUTF8 replaces invalid UTF-8 sequences with U+FFFD.
func toValidUTF8(s string) string {
	if s == "" || utf8.ValidString(s) {
		return s
	}
	return strings.ToValidUTF8(s, "\ufffd")
}

func (g *Guard) truncate(s string) string {
	if g.MaxResponseBytes > 0 && len(s) > g.MaxResponseBytes {
		// Back up to the last valid UTF-8 boundary to avoid splitting
		// a multi-byte character, which produces invalid UTF-8 that
		// gRPC proto marshaling rejects.
		cut := g.MaxResponseBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut] + "\n[truncated: response exceeded size limit]"
	}
	return s
}

func (g *Guard) ValidateResult(call ToolCall, result ToolResult) ToolResult {
	if result.CallID != call.ID {
		return ToolResult{
			CallID: call.ID,
			Error:  "plugin returned mismatched call ID",
		}
	}
	return result
}

func (g *Guard) ExecuteWithTimeout(ctx context.Context, exec PluginExecutor, call ToolCall) ToolResult {
	return g.ExecuteWithDeadline(ctx, exec, call, g.Timeout)
}

// ExecuteWithDeadline runs a plugin call with a caller-specified timeout.
func (g *Guard) ExecuteWithDeadline(ctx context.Context, exec PluginExecutor, call ToolCall, timeout time.Duration) ToolResult {
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	done := make(chan ToolResult, 1)
	go func() {
		done <- exec.Execute(callCtx, call)
	}()

	select {
	case result := <-done:
		return result
	case <-callCtx.Done():
		return ToolResult{
			CallID: call.ID,
			Error:  fmt.Sprintf("plugin %q timed out after %s", call.Plugin, timeout),
		}
	}
}

// bidiTimeout is the default wall-clock cap for a single ExecuteBidi
// call. Set much higher than g.Timeout because bidi callers (e.g. a
// Tln workflow) can legitimately run many MCP round-trips inside
// one call; the guard.Timeout protecting host integrity for unary
// runs would cut these off prematurely. Each inner CallbackRequest
// gets its own deadline via the host's RunAction → executeCall path,
// so the host is still protected against any one stuck callback.
const bidiTimeout = 30 * time.Minute

// ExecuteBidiWithTimeout runs a bidirectional-streaming plugin call
// with the default bidi timeout (30m). Inner callbacks each pick up
// their own normal guard.Timeout via the host's executeCall path.
func (g *Guard) ExecuteBidiWithTimeout(ctx context.Context, exec BidiExecutor, call ToolCall, cb CallbackHandler) ToolResult {
	return g.ExecuteBidiWithDeadline(ctx, exec, call, cb, bidiTimeout)
}

// ExecuteBidiWithDeadline is the deadline-explicit variant of
// ExecuteBidiWithTimeout.
func (g *Guard) ExecuteBidiWithDeadline(ctx context.Context, exec BidiExecutor, call ToolCall, cb CallbackHandler, timeout time.Duration) ToolResult {
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	done := make(chan ToolResult, 1)
	go func() {
		done <- exec.ExecuteBidi(callCtx, call, cb)
	}()

	select {
	case result := <-done:
		return result
	case <-callCtx.Done():
		return ToolResult{
			CallID: call.ID,
			Error:  fmt.Sprintf("plugin %q bidi timed out after %s", call.Plugin, timeout),
		}
	}
}
