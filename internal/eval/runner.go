package eval

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ScenarioResult is the outcome of running one scenario.
type ScenarioResult struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Reason string `json:"reason,omitempty"`
}

// EvalResult aggregates all scenario outcomes for one run.
type EvalResult struct {
	Tag      string           `json:"tag"`
	PassRate float64          `json:"pass_rate"`
	Passed   int              `json:"passed"`
	Total    int              `json:"total"`
	Results  []ScenarioResult `json:"results"`
}

// LoadBaseline reads a previously saved EvalResult from path.
// Returns nil if the file does not exist.
func LoadBaseline(path string) (*EvalResult, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read baseline %s: %w", path, err)
	}
	var r EvalResult
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("parse baseline %s: %w", path, err)
	}
	return &r, nil
}

// SaveBaseline writes an EvalResult to path, creating parent directories as needed.
func SaveBaseline(path string, r EvalResult) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// PriorBaselinePath returns the baseline in dir of the newest release
// before tag, for a release whose own baseline was not seeded before it was
// tagged: a tag cannot be moved to add the file afterwards, so the check
// falls back to the last seeded release instead of failing it outright.
// Returns "" when dir holds no earlier vX.Y.Z baseline.
func PriorBaselinePath(dir, tag string) (string, error) {
	want, ok := parseVersion(tag)
	if !ok {
		return "", nil
	}
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read baselines %s: %w", dir, err)
	}
	var best [3]int
	path := ""
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), ".json")
		if e.IsDir() || name == e.Name() {
			continue
		}
		v, ok := parseVersion(name)
		if !ok || !versionLess(v, want) || (path != "" && !versionLess(best, v)) {
			continue
		}
		best, path = v, filepath.Join(dir, e.Name())
	}
	return path, nil
}

// parseVersion parses a release tag vX.Y.Z; pre-release tags are not baselines.
func parseVersion(tag string) ([3]int, bool) {
	var v [3]int
	parts := strings.Split(strings.TrimPrefix(tag, "v"), ".")
	if !strings.HasPrefix(tag, "v") || len(parts) != 3 {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

func versionLess(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}
