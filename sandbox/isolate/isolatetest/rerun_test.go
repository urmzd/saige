package isolatetest

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
	"github.com/urmzd/humagen-sdk/sandbox/workspace"
)

// answer is what a scripted instance's Exec returns.
type answer struct {
	code int
	err  error
}

// scripted is an instance that gives one answer to every command.
type scripted struct {
	id    string
	a     answer
	execs int
}

func (i *scripted) ID() string { return i.id }
func (i *scripted) Exec(context.Context, isolate.Command, isolate.Stdio) (isolate.ExitStatus, error) {
	i.execs++
	return isolate.ExitStatus{Code: i.a.code}, i.a.err
}
func (i *scripted) Files() workspace.Workspace   { return nil }
func (i *scripted) Project() workspace.Workspace { return nil }
func (i *scripted) Me() workspace.Workspace      { return nil }
func (i *scripted) Close(context.Context) error  { return nil }

var errDied = fmt.Errorf("%w: docker: the container is exited with exit code 137, killed at its memory limit", isolate.ErrInstanceDied)

// Only a dead instance runs a check again, in a fresh instance and a bounded
// number of times. A check that fails is the answer the first time.
func TestRerunOnDeath(t *testing.T) {
	for _, c := range []struct {
		name string
		// The first instance's answer, then each fresh instance's.
		answers []answer
		// The answer returned, the fresh instances started and the
		// deaths reported.
		want   answer
		fresh  int
		deaths int
	}{
		{"a pass", []answer{{0, nil}}, answer{0, nil}, 0, 0},
		{"a failed check is not run again", []answer{{1, nil}}, answer{1, nil}, 0, 0},
		{"a command that could not start is not run again", []answer{{0, isolate.ErrStart}}, answer{0, isolate.ErrStart}, 0, 0},
		{"a death, then a pass", []answer{{0, errDied}, {0, nil}}, answer{0, nil}, 1, 1},
		{"a death, then a failed check", []answer{{0, errDied}, {1, nil}, {0, nil}}, answer{1, nil}, 1, 1},
		{"deaths up to the bound, then a pass", []answer{{0, errDied}, {0, errDied}, {0, nil}}, answer{0, nil}, 2, 2},
		{"deaths past the bound", []answer{{0, errDied}, {0, errDied}, {0, errDied}, {0, nil}}, answer{0, errDied}, 2, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			var insts []*scripted
			next := func() *scripted {
				i := &scripted{id: fmt.Sprint(len(insts)), a: c.answers[len(insts)]}
				insts = append(insts, i)
				return i
			}
			first := next()
			last, r, deaths := suite{}.rerunOnDeath(first, func() isolate.Instance { return next() }, "true")
			if r.code != c.want.code || !errors.Is(r.err, c.want.err) || (c.want.err == nil && r.err != nil) {
				t.Errorf("result: exit %d, err %v, want exit %d, err %v", r.code, r.err, c.want.code, c.want.err)
			}
			if got := len(insts) - 1; got != c.fresh {
				t.Errorf("%d fresh instances, want %d", got, c.fresh)
			}
			if len(deaths) != c.deaths {
				t.Errorf("%d deaths, want %d", len(deaths), c.deaths)
			}
			if last != insts[len(insts)-1] {
				t.Errorf("returned instance %s, want the last one started, %s", last.ID(), insts[len(insts)-1].id)
			}
			for _, i := range insts {
				if i.execs != 1 {
					t.Errorf("instance %s ran the check %d times, want once", i.id, i.execs)
				}
			}
		})
	}
}
