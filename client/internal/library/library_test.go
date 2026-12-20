package library

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanLPath(t *testing.T) {
	good := map[string]string{
		"Voss, Chris/Never Split.azw3":           "documents/Voss, Chris/Never Split.azw3",
		"documents/Voss, Chris/Never Split.azw3": "documents/Voss, Chris/Never Split.azw3",
		`Author\Book.mobi`:                       "documents/Author/Book.mobi",
	}
	for in, want := range good {
		if got, err := CleanLPath(in); err != nil || got != want {
			t.Errorf("CleanLPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "/etc/passwd", "../x.azw3", "a/../../x", "a//b", "./a", "a/\x00b"} {
		if got, err := CleanLPath(bad); err == nil {
			t.Errorf("CleanLPath(%q) = %q, want error", bad, got)
		}
	}
}

func TestOpenDropsThumbnails(t *testing.T) {
	root := t.TempDir()
	meta := `[
  {"lpath": "documents/A/One.azw3", "title": "One", "size": 12345678901234567890, "thumbnail": [333, 500, "AAAA"]},
  {"lpath": "documents/A/Two.pdf", "title": "Two", "thumbnail": null}
]`
	if err := os.WriteFile(filepath.Join(root, MetadataFile), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
	var seen []string
	l, err := OpenEach(root, func(abs string, b Book) {
		if abs != filepath.Join(root, "documents", "A", "One.azw3") {
			t.Errorf("abs = %q", abs)
		}
		if b[ThumbnailKey] == nil {
			t.Error("hook called without the thumbnail")
		}
		seen = append(seen, b.LPath())
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "documents/A/One.azw3" {
		t.Errorf("hook saw %v, want only One.azw3", seen)
	}
	if len(l.Books) != 2 {
		t.Fatalf("got %d books, want 2", len(l.Books))
	}
	for _, b := range l.Books {
		if _, ok := b[ThumbnailKey]; ok {
			t.Errorf("%s kept its thumbnail in memory", b.LPath())
		}
	}

	l.Put(Book{"lpath": "documents/B/Three.azw3", ThumbnailKey: []any{1, 1, "AAAA"}})
	if err := l.Save(); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(filepath.Join(root, MetadataFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), ThumbnailKey) {
		t.Errorf("saved file still has thumbnails:\n%s", out)
	}
	if !strings.Contains(string(out), "12345678901234567890") {
		t.Errorf("large number was not kept exactly:\n%s", out)
	}
}

func TestOpenEmptyOrMissing(t *testing.T) {
	for _, content := range []string{"", "  \n", "null", "[]"} {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, MetadataFile), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if l, err := Open(root); err != nil || len(l.Books) != 0 {
			t.Errorf("content %q: %d books, %v", content, len(l.Books), err)
		}
	}
	if l, err := Open(t.TempDir()); err != nil || len(l.Books) != 0 {
		t.Errorf("missing file: %v", err)
	}
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, MetadataFile), []byte(`{"not": "a list"}`), 0o644)
	if _, err := Open(root); err == nil {
		t.Error("a JSON object should be an error")
	}
}
