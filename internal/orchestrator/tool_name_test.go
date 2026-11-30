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
		{"jira__search_issues", "jira", "search_issues", false},
		{"appsignal__get_applications", "appsignal", "get_applications", false},
		{"brave_search__search", "brave_search", "search", false},
		{"myapp.myapp__list-org-units", "myapp", "myapp__list-org-units", false},
		{"jira__get-issue-details", "jira", "get-issue-details", false},
		{"depot__depot__create-item", "depot", "depot__create-item", false},
		{"_meta__load_tools", "_meta", "load_tools", false},
		{"weaviate__ask_knowledge", "weaviate", "ask_knowledge", false},
		{"mcp.jira__search", "mcp", "jira__search", false},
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
