package local

import (
	"context"
	"errors"
	"strings"
	"testing"

	"gitlab.com/tanevanwifferen1/singularity/internal/beads/beadstest"
	"gitlab.com/tanevanwifferen1/singularity/internal/service"
)

// The sentinels decide the code on the wire (plan section 3.9).
func TestBeadsGraphErrorSentinels(t *testing.T) {
	e := newBeadsEnv(t)
	beadstest.Workspace(t, e.api, "api")
	e.fake.Set("list", `[{"id":"api-1","dependencies":[{"depends_on_id":"api-2","type":"blocks"}]},
		{"id":"api-2","dependencies":[{"depends_on_id":"api-1","type":"waits-for"}]}]`)
	graph := func(id string, depth int) error {
		_, err := e.beads.Graph(context.Background(), service.BeadsTarget{Project: "proj-x"}, id,
			service.BeadsGraphOptions{Depth: depth})
		return err
	}
	for name, tc := range map[string]struct {
		err      error
		sentinel error
		message  string
	}{
		"cycle":          {graph("api-1", 0), service.ErrConflict, "dependency cycle"},
		"unknown bead":   {graph("api-9", 0), service.ErrNotFound, "api-9"},
		"negative depth": {graph("api-1", -1), service.ErrInvalidRequest, "depth"},
	} {
		if !errors.Is(tc.err, tc.sentinel) || !strings.Contains(tc.err.Error(), tc.message) {
			t.Errorf("%s: %v, want %v naming %q", name, tc.err, tc.sentinel, tc.message)
		}
	}
	e.fake.Fail("list", 1, "", "Error: the database is on fire")
	if err := graph("api-1", 0); !errors.Is(err, service.ErrBeadsFailed) {
		t.Errorf("bd failure: %v", err)
	}
}
