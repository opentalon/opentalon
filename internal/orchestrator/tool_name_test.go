package orchestrator

import "testing"

func TestParseToolName(t *testing.T) {
	tests := []struct {
		input      string
		wantPlugin string
		wantAction string
		wantErr    bool
	}{
		{"brave-search.search", "brave-search", "search", false},
		{"gitlab.analyze_code", "gitlab", "analyze_code", false},
		{"a.b.c", "a.b", "c", false},
		{"noaction", "", "", true},
		{".nodot", "", "", true},
		{"nodot.", "", "", true},
		// canonical double-underscore format (provider-safe function names)
		{"jira__search_issues", "jira", "search_issues", false},
		{"appsignal__get_applications", "appsignal", "get_applications", false},
		{"brave_search__search", "brave_search", "search", false},
		// hyphenated MCP action names
		{"myapp.myapp__list-org-units", "myapp", "myapp__list-org-units", false},
		{"jira__get-issue-details", "jira", "get-issue-details", false},
		// canonical "__" form round-trips, including MCP-bridged actions whose
		// action part itself contains "__" (split on the FIRST "__").
		{"depot__depot__create-item", "depot", "depot__create-item", false},
		{"_meta__load_tools", "_meta", "load_tools", false},
		{"weaviate__ask_knowledge", "weaviate", "ask_knowledge", false},
		// the legacy dot form is still decoded first when a name carries a dot,
		// so a dotted alias whose action contains "__" disambiguates by the dot.
		{"mcp.jira__search", "mcp", "jira__search", false},
		// natural-language fragments must be rejected
		{"` syntax). Let me know which action you'd like to perform!", "", "", true},
		{"plugin.action with spaces", "", "", true},
		{"plugin.action!", "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			p, a, err := parseToolName(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("err = %v, wantErr = %v", err, tt.wantErr)
			}
			if p != tt.wantPlugin || a != tt.wantAction {
				t.Errorf("got (%q, %q), want (%q, %q)", p, a, tt.wantPlugin, tt.wantAction)
			}
		})
	}
}
