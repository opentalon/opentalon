package orchestrator

import "testing"

func TestExtractJSON(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{`{"type": "direct"}`, `{"type": "direct"}`},
		{"```json\n{\"type\": \"direct\"}\n```", `{"type": "direct"}`},
		{"```\n{\"type\": \"direct\"}\n```", `{"type": "direct"}`},
		{"  {\"type\": \"direct\"}  ", `{"type": "direct"}`},
		{"```json\n{\"key\": \"val\", // a comment\n\"num\": 1}\n```", "{\"key\": \"val\", \n\"num\": 1}"},
		{`{"url": "https://example.com"}`, `{"url": "https://example.com"}`},
		{`{"q": "say \"//\" twice"} // note`, `{"q": "say \"//\" twice"} `},
	} {
		if got := extractJSON(tt.input); got != tt.want {
			t.Errorf("extractJSON(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}
