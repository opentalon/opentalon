package eval

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPriorBaselinePath(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"v0.3.0.json", "v0.4.1.json", "v0.10.0.json", "v0.4.0-rc.1.json", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for tag, want := range map[string]string{
		"v0.5.0":  "v0.4.1.json",
		"v0.4.1":  "v0.3.0.json",
		"v0.11.0": "v0.10.0.json", // numeric, not lexical, order
		"v0.3.0":  "",
		"master":  "",
	} {
		got, err := PriorBaselinePath(dir, tag)
		if err != nil {
			t.Fatalf("%s: %v", tag, err)
		}
		if want != "" {
			want = filepath.Join(dir, want)
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", tag, got, want)
		}
	}
	if got, err := PriorBaselinePath(filepath.Join(dir, "missing"), "v1.0.0"); got != "" || err != nil {
		t.Errorf("missing dir: got %q, %v", got, err)
	}
}
