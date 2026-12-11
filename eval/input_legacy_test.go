package eval

import (
	"testing"

	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/agent/workspace"
)

// A ref written before the Humagen rename reaches the workspace resolver.
func TestResolverForReadsTheOldArtifactScheme(t *testing.T) {
	var r types.Resolver = DirResolver(t.TempDir())
	resolvers := map[string]types.Resolver{workspace.URIScheme: r}
	for _, ref := range []string{workspace.URIScheme + "://abc", workspace.LegacyURIScheme + "://abc"} {
		loc, got := resolverFor(types.Source{Ref: ref}, resolvers)
		if got == nil || loc != ref {
			t.Fatalf("%s: resolver %v, locator %q", ref, got, loc)
		}
	}
}
