package ui

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/*.golden from the current views")

// Golden views are compared without color (ANSI stripped): every meaning
// must already be carried by text labels.
func TestGoldenViews(t *testing.T) {
	screens := []struct {
		name string
		keys []string
	}{
		{"overview", nil},
		{"timeline", []string{"j", "enter", "j", "space"}},
		{"diff", []string{"j", "enter", "j", "enter", ".", "."}},
		{"commit", []string{".", ".", "j", "j", "enter", "enter"}},
		{"help", []string{"?"}},
	}
	sizes := [][2]int{{80, 24}, {60, 20}, {140, 40}, {230, 40}}
	for _, sc := range screens {
		for _, sz := range sizes {
			name := fmt.Sprintf("%s_%dx%d", sc.name, sz[0], sz[1])
			t.Run(name, func(t *testing.T) {
				m := newJourney(t, sz[0], sz[1])
				press(m, sc.keys...)
				checkGolden(t, name, screenText(m))
			})
		}
	}
}

func checkGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./internal/ui -update)", err)
	}
	if got != string(want) {
		t.Errorf("view differs from %s (run go test ./internal/ui -update to accept):\n--- got\n%s\n--- want\n%s", path, got, want)
	}
}
