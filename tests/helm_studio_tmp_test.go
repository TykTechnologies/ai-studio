// tests/helm_studio_tmp_test.go
//
// The Studio pod's /tmp. Kubernetes refuses a pod with two mounts at one path or
// two volumes of one name.
//
// Skips when helm is not installed.
package tests

import (
	"path"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHelmStudioTmp(t *testing.T) {
	const mounts, volumes = "extraVolumeMounts[0].", "extraVolumes[0]."
	empty := map[string]any{}
	for name, tc := range map[string]struct {
		set    []string
		volume string // at /tmp, "" for none
		source any
	}{
		"default":    {nil, "studio-tmp", empty},
		"size limit": {[]string{"tmp.sizeLimit=2Gi"}, "studio-tmp", map[string]any{"sizeLimit": "2Gi"}},
		"no value":   {[]string{"tmp=null"}, "studio-tmp", empty}, // as with --reuse-values
		"off":        {[]string{"tmp.enabled=false"}, "", nil},
		"own mount": {[]string{mounts + "name=tmp", mounts + "mountPath=/tmp", volumes + "name=tmp", volumes + "emptyDir.medium=Memory"},
			"tmp", map[string]any{"medium": "Memory"}},
		"own mount with a slash": {[]string{mounts + "name=tmp", mounts + "mountPath=/tmp/", volumes + "name=tmp", volumes + "emptyDir.medium=Memory"},
			"tmp", map[string]any{"medium": "Memory"}},
		"mount elsewhere": {[]string{mounts + "name=tmp", mounts + "mountPath=/tmp/cache", volumes + "name=tmp", volumes + "emptyDir.medium=Memory"},
			"studio-tmp", empty},
	} {
		t.Run(name, func(t *testing.T) {
			var args []string
			for _, s := range tc.set {
				args = append(args, "--set", s)
			}
			d := renderedDoc(t, helmTemplate(t, args...), "Deployment", "test-midsommar")
			require.NotNil(t, d)
			var at []string
			mounted, _ := studioContainer(t, d)["volumeMounts"].([]any)
			for _, m := range mounted {
				if m := m.(map[string]any); path.Clean(m["mountPath"].(string)) == "/tmp" {
					at = append(at, m["name"].(string))
				}
			}
			sources := map[string]any{}
			all, _ := dig(t, d, "spec", "template", "spec", "volumes").([]any)
			for _, v := range all {
				v := v.(map[string]any)
				assert.NotContains(t, sources, v["name"], "one volume of a name")
				sources[v["name"].(string)] = v["emptyDir"]
			}
			if tc.volume == "" {
				assert.Empty(t, at)
				assert.NotContains(t, sources, "studio-tmp")
				return
			}
			require.Equal(t, []string{tc.volume}, at)
			assert.Equal(t, tc.source, sources[tc.volume])
			assert.Equal(t, tc.volume == "studio-tmp", sources["studio-tmp"] != nil)
		})
	}
}
