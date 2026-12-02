package skills

import (
	"errors"
	"strings"
	"testing"
	"testing/fstest"
)

func TestSnapshotNameFromDir(t *testing.T) {
	fsys := fstest.MapFS{
		"release/SKILL.md": {Data: []byte("---\ndescription: Cut a release.\n---\nTag.\n")},
		"other/SKILL.md":   {Data: []byte("---\nname: wrong\ndescription: d\n---\nb\n")},
	}
	if _, err := Snapshot(fsys, "release", SnapshotOptions{}); !errors.Is(err, ErrInvalidSkill) {
		t.Fatalf("without NameFromDir a missing name must fail: %v", err)
	}
	s, err := Snapshot(fsys, "release", SnapshotOptions{NameFromDir: true})
	if err != nil || s.Name != "release" {
		t.Fatalf("NameFromDir: %+v, %v", s.SkillMeta, err)
	}
	if _, err := Snapshot(fsys, "other", SnapshotOptions{NameFromDir: true}); !errors.Is(err, ErrInvalidSkill) {
		t.Fatalf("a name that does not match its directory must still fail: %v", err)
	}
}

func TestFileSkill(t *testing.T) {
	raw := []byte("---\ndescription: Make a component.\n---\nMake it.\n")
	s, err := FileSkill(Frontmatter{"name": "frontend-component", "description": "Make a component.", "allowed-tools": []string{"Read"}}, "Make it.\n", raw, SnapshotOptions{Source: "repo:x"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Trusted || s.Source != "repo:x" || len(s.Resources) != 0 || !strings.HasPrefix(s.Hash, "sha256:") || s.AllowedTools[0] != "Read" {
		t.Fatalf("%+v", s.SkillMeta)
	}
	if _, err := FileSkill(Frontmatter{"name": "Bad Name", "description": "d"}, "", raw, SnapshotOptions{}); !errors.Is(err, ErrInvalidSkill) {
		t.Fatalf("invalid name: %v", err)
	}
	if _, err := FileSkill(Frontmatter{"name": "x", "description": "d"}, "", raw, SnapshotOptions{Bounds: Bounds{MaxFileBytes: 4}}); !errors.Is(err, ErrBoundsExceeded) {
		t.Fatalf("bounds: %v", err)
	}
}

func TestSnapshotFiles(t *testing.T) {
	files := map[string][]byte{SkillFile: []byte("---\ndescription: d\n---\nb\n"), "ref.md": []byte("r")}
	s, err := SnapshotFiles("x", files, SnapshotOptions{NameFromDir: true, Source: "repo:x"})
	if err != nil || s.Name != "x" || len(s.Resources) != 1 || s.Resources[0].Path != "ref.md" {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err := SnapshotFiles("x", map[string][]byte{"ref.md": nil}, SnapshotOptions{}); !errors.Is(err, ErrInvalidSkill) {
		t.Fatalf("no SKILL.md: %v", err)
	}
}
