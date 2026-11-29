package orchestrator

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSanitizeCleanContent(t *testing.T) {
	g := NewGuard()
	result := g.Sanitize(ToolResult{CallID: "1", Content: "all good"})
	if result.Content != "all good" {
		t.Errorf("clean content should be unchanged, got %q", result.Content)
	}
}

func TestSanitizeTruncatesLargeContent(t *testing.T) {
	g := NewGuard()
	g.MaxResponseBytes = 100

	bigContent := strings.Repeat("x", 200)
	result := g.Sanitize(ToolResult{CallID: "1", Content: bigContent})

	if len(result.Content) <= 100 {
		t.Error("truncated content should include notice, making it longer than limit")
	}
	if !strings.Contains(result.Content, "[truncated") {
		t.Errorf("should contain truncation notice, got %q", result.Content)
	}
	if strings.HasPrefix(result.Content, strings.Repeat("x", 101)) {
		t.Error("content body should be truncated to max bytes")
	}
}

func TestSanitizeEmptyContent(t *testing.T) {
	g := NewGuard()
	result := g.Sanitize(ToolResult{CallID: "1", Content: ""})
	if result.Content != "" {
		t.Errorf("empty content should remain empty, got %q", result.Content)
	}
}

func TestSanitizeAlsoSanitizesError(t *testing.T) {
	// The error field is bounded and its encoding repaired like the content.
	g := NewGuard()
	g.MaxResponseBytes = 10
	result := g.Sanitize(ToolResult{
		CallID: "1",
		Error:  "fail\xffed: " + strings.Repeat("x", 20),
	})
	// The first 10 bytes are kept, the invalid byte among them replaced.
	if want := "fail�ed: x\n[truncated: response exceeded size limit]"; result.Error != want {
		t.Errorf("error = %q, want %q", result.Error, want)
	}
}

func TestValidateResultMatchingID(t *testing.T) {
	g := NewGuard()
	call := ToolCall{ID: "call_1"}
	result := ToolResult{CallID: "call_1", Content: "ok"}

	validated := g.ValidateResult(call, result)
	if validated.Error != "" {
		t.Errorf("valid result should not have error, got %q", validated.Error)
	}
}

func TestValidateResultMismatchedID(t *testing.T) {
	g := NewGuard()
	call := ToolCall{ID: "call_1"}
	result := ToolResult{CallID: "call_99", Content: "ok"}

	validated := g.ValidateResult(call, result)
	if validated.Error == "" {
		t.Error("mismatched call ID should produce error")
	}
	if validated.CallID != "call_1" {
		t.Errorf("validated CallID should be corrected to %q, got %q", "call_1", validated.CallID)
	}
}

type slowExecutor struct {
	delay time.Duration
}

func (s *slowExecutor) Execute(_ context.Context, call ToolCall) ToolResult {
	time.Sleep(s.delay)
	return ToolResult{CallID: call.ID, Content: "done"}
}

func TestExecuteWithTimeoutSuccess(t *testing.T) {
	g := NewGuard()
	g.Timeout = 2 * time.Second
	exec := &slowExecutor{delay: 10 * time.Millisecond}

	result := g.ExecuteWithTimeout(context.Background(), exec, ToolCall{ID: "1", Plugin: "test"})
	if result.Error != "" {
		t.Errorf("should succeed, got error: %s", result.Error)
	}
	if result.Content != "done" {
		t.Errorf("content = %q, want done", result.Content)
	}
}

func TestExecuteWithTimeoutExpired(t *testing.T) {
	g := NewGuard()
	g.Timeout = 50 * time.Millisecond
	exec := &slowExecutor{delay: 5 * time.Second}

	result := g.ExecuteWithTimeout(context.Background(), exec, ToolCall{ID: "1", Plugin: "slowplugin"})
	if result.Error == "" {
		t.Fatal("should timeout")
	}
	if !strings.Contains(result.Error, "timed out") {
		t.Errorf("error should mention timeout, got %q", result.Error)
	}
	if !strings.Contains(result.Error, "slowplugin") {
		t.Errorf("error should mention plugin name, got %q", result.Error)
	}
}

func TestGuardDefaultValues(t *testing.T) {
	g := NewGuard()
	if g.MaxResponseBytes != DefaultMaxResponseBytes {
		t.Errorf("MaxResponseBytes = %d, want %d", g.MaxResponseBytes, DefaultMaxResponseBytes)
	}
	if g.Timeout != DefaultTimeout {
		t.Errorf("Timeout = %s, want %s", g.Timeout, DefaultTimeout)
	}
}

func TestSanitizeNoTruncateWithinLimit(t *testing.T) {
	g := NewGuard()
	g.MaxResponseBytes = 1000
	content := strings.Repeat("a", 500)

	result := g.Sanitize(ToolResult{CallID: "1", Content: content})
	if strings.Contains(result.Content, "[truncated") {
		t.Error("should not truncate content within limit")
	}
}

func TestSanitizeZeroMaxDisablesTruncation(t *testing.T) {
	g := NewGuard()
	g.MaxResponseBytes = 0
	content := strings.Repeat("x", 100000)

	result := g.Sanitize(ToolResult{CallID: "1", Content: content})
	if strings.Contains(result.Content, "[truncated") {
		t.Error("MaxResponseBytes=0 should disable truncation")
	}
}

func TestTruncatePreservesUTF8Boundary(t *testing.T) {
	g := NewGuard()
	// "ä" is 2 bytes (0xC3 0xA4); set limit to split mid-character
	g.MaxResponseBytes = 5
	content := "abcdä" // 4 bytes + 2 bytes = 6 bytes
	result := g.Sanitize(ToolResult{CallID: "1", Content: content})
	if !utf8.ValidString(result.Content) {
		t.Errorf("truncated content is not valid UTF-8: %q", result.Content)
	}
	if !strings.HasPrefix(result.Content, "abcd") {
		t.Errorf("unexpected prefix: %q", result.Content)
	}
}

func TestSanitizeReplacesInvalidUTF8(t *testing.T) {
	g := NewGuard()
	// 0xff is invalid UTF-8
	content := "hello\xffworld"
	result := g.Sanitize(ToolResult{CallID: "1", Content: content})
	if !utf8.ValidString(result.Content) {
		t.Errorf("content still contains invalid UTF-8: %q", result.Content)
	}
	if !strings.Contains(result.Content, "hello") || !strings.Contains(result.Content, "world") {
		t.Errorf("valid parts lost: %q", result.Content)
	}
}

func TestSanitizeReplacesInvalidUTF8InStructuredContent(t *testing.T) {
	g := NewGuard()
	structured := "{\"key\":\"val\xfeue\"}"
	result := g.Sanitize(ToolResult{CallID: "1", StructuredContent: structured})
	if !utf8.ValidString(result.StructuredContent) {
		t.Errorf("structured content still contains invalid UTF-8: %q", result.StructuredContent)
	}
}

func TestSanitizeOversizedStructuredContentBecomesError(t *testing.T) {
	g := NewGuard()
	g.MaxResponseBytes = 10
	out := g.Sanitize(ToolResult{CallID: "1", Content: "ok", StructuredContent: `{"a":"0123456789"}`})
	if out.StructuredContent != "" {
		t.Errorf("oversized structured content must not be returned, got %q", out.StructuredContent)
	}
	if !strings.Contains(out.Error, "18 bytes") || !strings.Contains(out.Error, "10") || !strings.Contains(out.Error, "max_response_bytes") {
		t.Errorf("error = %q, want size, limit and config key", out.Error)
	}
}

func TestSanitizeStructuredContentAtLimitPassesIntact(t *testing.T) {
	g := NewGuard()
	in := `{"a":"0123456789"}`
	g.MaxResponseBytes = len(in)
	out := g.Sanitize(ToolResult{CallID: "1", StructuredContent: in})
	if out.StructuredContent != in || out.Error != "" {
		t.Errorf("at-limit structured content changed: %+v", out)
	}
}

func TestSanitizeOversizedStructuredContentKeepsExistingError(t *testing.T) {
	g := NewGuard()
	g.MaxResponseBytes = 15
	out := g.Sanitize(ToolResult{CallID: "1", Error: "plugin failed", StructuredContent: `{"a":"0123456789"}`})
	if out.Error != "plugin failed" || out.StructuredContent != "" {
		t.Errorf("got %+v", out)
	}
}
