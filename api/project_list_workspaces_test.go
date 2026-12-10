package api

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// projectListWorkspaces scopes GET /projects to the Workspaces the caller
// reads (0 standing in for the Default too) and narrows that by
// ?workspace_id=, never widening it. The Enterprise list tests
// (TestProjectsAPI_CRUDAndWorkspaces) cover it end to end.
func TestProjectListWorkspaces(t *testing.T) {
	f := newWorkspaceFixture(t)
	read := authz.Read("projects")
	callers := f.callers(read)
	withDefault := authz.Grants{Global: authz.NewSet(), Workspaces: map[uint]authz.Set{f.def: authz.NewSet(read), f.w1: authz.NewSet(read)}}
	q := func(id uint) string { return "workspace_id=" + strconv.FormatUint(uint64(id), 10) }

	cases := []struct {
		name  string
		g     *authz.Grants
		query string
		want  []uint // nil: every Workspace
	}{
		{"global, no filter", ptr(callers["global"]), "", nil},
		{"global, filter W1", ptr(callers["global"]), q(f.w1), []uint{f.w1}},
		{"global, filter Default adds 0", ptr(callers["global"]), q(f.def), []uint{f.def, 0}},
		{"scoped W1, no filter", ptr(callers["scopedW1"]), "", []uint{f.w1}},
		{"scoped W1, filter W1", ptr(callers["scopedW1"]), q(f.w1), []uint{f.w1}},
		{"scoped W1, filter W2 is empty, not widened", ptr(callers["scopedW1"]), q(f.w2), []uint{}},
		{"scoped with Default adds 0", &withDefault, "", []uint{f.def, f.w1, 0}},
		{"no grants", ptr(callers["none"]), "", []uint{}},
		{"no authz context under /api/v1 denies", nil, "", []uint{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, w := f.ctx(tc.g, tc.query)
			got, _, ok := f.api.projectListWorkspaces(c)
			require.True(t, ok, w.Body.String())
			if tc.want == nil {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got, "a scoped list is never every Workspace")
			assert.ElementsMatch(t, tc.want, got)
		})
	}

	for _, raw := range []string{"workspace_id=abc", "workspace_id=0", "workspace_id=-1"} {
		g := callers["global"]
		c, w := f.ctx(&g, raw)
		_, _, ok := f.api.projectListWorkspaces(c)
		assert.False(t, ok, raw)
		assert.Equal(t, http.StatusBadRequest, w.Code, raw)
	}
}

func ptr[T any](v T) *T { return &v }
