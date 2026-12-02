package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
)

// RestoreResources attaches the verified bytes of each listed resource to a
// deserialized skill. The caller must first verify the persisted skill
// metadata and body using its own immutable snapshot identity.
func RestoreResources(skill Skill, files map[string][]byte) (Skill, error) {
	if len(files) != len(skill.Resources) {
		return Skill{}, fmt.Errorf("%w: resource count does not match skill %s", ErrIntegrity, skill.Name)
	}
	restored := make(map[string][]byte, len(files))
	last := ""
	for _, file := range skill.Resources {
		clean, err := CleanResourcePath(file.Path)
		if err != nil || clean != file.Path || clean == SkillFile || clean <= last {
			return Skill{}, fmt.Errorf("%w: invalid resource path %q in skill %s", ErrIntegrity, file.Path, skill.Name)
		}
		data, ok := files[clean]
		sum := sha256.Sum256(data)
		if !ok || int64(len(data)) != file.Size || hex.EncodeToString(sum[:]) != file.SHA256 {
			return Skill{}, fmt.Errorf("%w: %s in skill %s", ErrIntegrity, clean, skill.Name)
		}
		last = clean
		restored[clean] = slices.Clone(data)
	}
	skill.Resources = slices.Clone(skill.Resources)
	skill.files = restored
	return skill, nil
}
