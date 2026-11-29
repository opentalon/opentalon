package orchestrator

import "strings"

// extractJSON pulls the JSON out of a model reply that may wrap it in markdown
// code fences or carry // comments.
func extractJSON(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.Index(s, "```json"); idx >= 0 {
		s = s[idx+7:]
		if end := strings.Index(s, "```"); end >= 0 {
			s = strings.TrimSpace(s[:end])
		}
	} else if idx := strings.Index(s, "```"); idx >= 0 {
		s = s[idx+3:]
		if end := strings.Index(s, "```"); end >= 0 {
			s = strings.TrimSpace(s[:end])
		}
	}
	return stripJSONLineComments(s)
}

// stripJSONLineComments removes // comments from JSON text while preserving
// double-slash sequences inside quoted strings.
func stripJSONLineComments(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	inString := false
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			sb.WriteByte(c)
			escaped = false
			continue
		}
		if inString {
			sb.WriteByte(c)
			switch c {
			case '\\':
				escaped = true
			case '"':
				inString = false
			}
			continue
		}
		// Outside string: check for //
		if c == '/' && i+1 < len(s) && s[i+1] == '/' {
			// Skip until end of line.
			for i < len(s) && s[i] != '\n' {
				i++
			}
			// Preserve the newline itself.
			if i < len(s) {
				sb.WriteByte('\n')
			}
			continue
		}
		if c == '"' {
			inString = true
		}
		sb.WriteByte(c)
	}
	return sb.String()
}
