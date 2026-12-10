package gitsrc

import "testing"

func TestClassifyDiff(t *testing.T) {
	text := []byte("diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-a\n+b\n\\ No newline at end of file\n")
	if d := ClassifyDiff(text, false, 3); len(d.Hunks) != 1 || len(d.Hunks[0].Lines) != 2 || d.Unavailable != "" {
		t.Errorf("text diff = %+v", d)
	}
	bin := []byte("diff --git a/l.png b/l.png\nindex 1..2 100644\nBinary files a/l.png and b/l.png differ\n")
	if d := ClassifyDiff(bin, false, 9); d.Unavailable != "binary file" || d.Size != 9 {
		t.Errorf("binary diff = %+v", d)
	}
	if d := ClassifyDiff([]byte("GIT binary patch\nliteral 3\n"), false, 1); d.Unavailable != "binary file" {
		t.Errorf("binary patch = %+v", d)
	}
	if d := ClassifyDiff(text, true, 5<<20); d.Unavailable != "diff over the 1 MB preview limit" || d.Size != 5<<20 {
		t.Errorf("truncated = %+v", d)
	}
	if d := ClassifyDiff(nil, false, 0); len(d.Hunks) != 0 || d.Unavailable != "" || d.Lazy {
		t.Errorf("empty = %+v", d)
	}
}
