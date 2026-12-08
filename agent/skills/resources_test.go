package skills_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/skills"
)

func TestRestoreResourcesVerifiesAndCopiesBytes(t *testing.T) {
	data := []byte("read this")
	sum := sha256.Sum256(data)
	const path = "references/guide.md"
	skill := skills.Skill{Resources: []skills.SkillResource{{Path: path, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}}}
	if _, err := skills.RestoreResources(skill, map[string][]byte{path: []byte("wrong")}); !errors.Is(err, skills.ErrIntegrity) {
		t.Fatalf("restored invalid resource: %v", err)
	}
	got, err := skills.RestoreResources(skill, map[string][]byte{path: data})
	if err != nil {
		t.Fatal(err)
	}
	data[0] = 'R'
	out, _, err := got.ReadResource(path, 64)
	if err != nil || string(out) != "read this" {
		t.Fatalf("restored resource = %q, %v", out, err)
	}
}
