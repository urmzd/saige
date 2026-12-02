package event

// TypeContextLoaded records the repository files supplied to a turn.
const TypeContextLoaded = "run.context.loaded.v1"

// ContextLoaded records repository guidance by provenance. It carries no
// instruction or skill body.
type ContextLoaded struct {
	Repository    string        `json:"repository"`
	Ref           string        `json:"ref"`
	Digest        string        `json:"digest"`
	Files         []ContextFile `json:"files"`
	OfferedSkills []string      `json:"offered_skills,omitempty"`
}

// ContextFile is the provenance and rendering status of a repository file.
type ContextFile struct {
	Path     string   `json:"path"`
	Format   string   `json:"format"`
	Hash     string   `json:"hash"`
	Bytes    int      `json:"bytes"`
	Scope    []string `json:"scope,omitempty"`
	Status   string   `json:"status"`
	Reason   string   `json:"reason,omitempty"`
	Stripped int      `json:"stripped,omitempty"`
}

// Type implements Body.
func (ContextLoaded) Type() string { return TypeContextLoaded }

func (ContextLoaded) isBody() {}

func init() {
	Register(Entry{
		Type: TypeContextLoaded, OptIn: true, New: func() Body { return new(ContextLoaded) },
		Render: render(func(_ Envelope, b ContextLoaded) string {
			return line("repository guidance from", b.Repository+"@"+b.Ref)
		}),
	})
}
