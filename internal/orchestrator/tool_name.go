package orchestrator

import (
	"strings"

	"github.com/opentalon/opentalon/pkg/toolfqn"
)

func toolFQN(plugin, action string) string {
	return toolfqn.Join(plugin, action)
}

func parseToolName(s string) (plugin, action string, err error) {
	return toolfqn.Split(s)
}

func underscored(name string) string {
	return strings.ReplaceAll(name, "-", "_")
}
