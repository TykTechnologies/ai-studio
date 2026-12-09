package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// retargetRouter is internalHostRouter with tools and datasources too.
func retargetRouter(a *API, admin bool) *gin.Engine {
	perms := authz.NewSet(authz.Write("llms"), authz.Publish("llms"), authz.Write("embedders"),
		authz.Write("plugins"), authz.Publish("plugins"), authz.Write("filters"),
		authz.Write("tools"), authz.Publish("tools"), authz.Write("datasources"), authz.Publish("datasources"),
		// secrets:read, so a $SECRET/ reference is not what refuses a write.
		authz.Read("secrets"))
	r := gin.New()
	r.Use(func(c *gin.Context) {
		authz.WithContext(c, authz.NewContext(7, admin, func() (authz.Set, error) { return perms, nil }))
		c.Set("user", &models.User{ID: 7, Email: "editor@example.com", IsAdmin: admin})
		c.Next()
	})
	r.POST("/llms", a.createLLM)
	r.PATCH("/llms/:id", a.updateLLM)
	r.POST("/embedders", a.createEmbedder)
	r.PATCH("/embedders/:id", a.updateEmbedder)
	r.POST("/plugins", a.createPlugin)
	r.PATCH("/plugins/:id", a.updatePlugin)
	r.POST("/filters", a.createFilter)
	r.PATCH("/filters/:id", a.updateFilter)
	r.POST("/tools", a.createTool)
	r.PATCH("/tools/:id", a.updateTool)
	r.POST("/datasources", a.createDatasource)
	r.PATCH("/datasources/:id", a.updateDatasource)
	return r
}

// retargetCase is one asset type: how to create it with the switch on, how
// to write asset id with the given host (allow nil leaves the switch out),
// and its stored switch.
type retargetCase struct {
	name     string
	path     string
	create   func(host string) any
	write    func(id, host string, allow *bool) any
	stored   func(id string) bool
	createID func(body []byte) string
	// explicit: every write carries the switch (a guardrail's config), so
	// leaving it out is sending it off.
	explicit bool
}

func jsonAPIID(t *testing.T) func([]byte) string {
	return func(body []byte) string { return fmt.Sprint(createdID(t, body)) }
}

func jsonAPIBody(typ string, attrs map[string]any, allow *bool) map[string]any {
	if allow != nil {
		attrs["allow_internal_host"] = *allow
	}
	return map[string]any{"data": map[string]any{"type": typ, "attributes": attrs}}
}

// C-M6: an asset's "Allow internal host" switch does not follow it to new
// hosts. With the switch on, a non-admin who may write the asset is refused
// (403) a write that changes its hosts, and may still make any other edit;
// an administrator's host change clears the switch unless the request sets
// it again. With the switch off, a host change needs no administrator.
func TestAllowInternalHost_RetargetNeedsAdmin(t *testing.T) {
	t.Setenv("ALLOW_INTERNAL_NETWORK_ACCESS", "")
	t.Setenv("LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS", "")
	a, db := setupTestAPI(t)
	if a.config != nil {
		testMode := a.config.TestMode
		a.config.TestMode = false
		defer func() { a.config.TestMode = testMode }()
	}
	editor := retargetRouter(a, false)
	admin := retargetRouter(a, true)
	on, off := true, false

	toolSpec := func(host string) string {
		return base64.StdEncoding.EncodeToString([]byte(`{"openapi":"3.0.0","info":{"title":"t","version":"1"},"servers":[{"url":"http://` +
			host + `:8080"}],"paths":{"/x":{"get":{"operationId":"getX","responses":{"200":{"description":"ok"}}}}}}`))
	}
	var stored = func(model any) func(id string) bool {
		return func(id string) bool {
			require.NoError(t, db.First(model, id).Error)
			switch m := model.(type) {
			case *models.LLM:
				return m.AllowInternalHost
			case *models.Tool:
				return m.AllowInternalHost
			case *models.Datasource:
				return m.AllowInternalHost
			case *models.Embedder:
				return m.AllowInternalHost
			case *models.Plugin:
				return m.AllowInternalHost
			}
			t.Fatalf("no switch on %T", model)
			return false
		}
	}
	n := 0
	uniq := func(prefix string) string { n++; return fmt.Sprintf("%s-%d", prefix, n) }

	cases := []retargetCase{{
		name: "llm", path: "/llms",
		create: func(host string) any {
			return withAttrs(llmRefBody(uniq("rt-llm"), "sk-plain", nil), map[string]any{
				"vendor": string(models.OLLAMA), "api_endpoint": "http://" + host + ":11434", "allow_internal_host": true})
		},
		write: func(_, host string, allow *bool) any {
			return jsonAPIBody("LLM", map[string]any{"api_endpoint": "http://" + host + ":11434", "short_description": uniq("d")}, allow)
		},
		stored: stored(&models.LLM{}), createID: jsonAPIID(t),
	}, {
		name: "embedder", path: "/embedders",
		create: func(host string) any {
			return jsonAPIBody("embedders", map[string]any{"name": uniq("rt-embedder"), "vendor": "ollama",
				"endpoint": "http://" + host + ":11434", "model": "nomic", "privacy_score": 10}, &on)
		},
		write: func(_, host string, allow *bool) any {
			return jsonAPIBody("embedders", map[string]any{"endpoint": "http://" + host + ":11434", "description": uniq("d")}, allow)
		},
		stored: stored(&models.Embedder{}), createID: jsonAPIID(t),
	}, {
		name: "tool", path: "/tools",
		create: func(host string) any {
			return jsonAPIBody("tools", map[string]any{"name": uniq("rt-tool"), "tool_type": models.ToolTypeREST,
				"oas_spec": toolSpec(host), "privacy_score": 1}, &on)
		},
		write: func(_, host string, allow *bool) any {
			return jsonAPIBody("tools", map[string]any{"name": uniq("rt-tool"), "tool_type": models.ToolTypeREST,
				"oas_spec": toolSpec(host), "privacy_score": 1}, allow)
		},
		stored: stored(&models.Tool{}), createID: jsonAPIID(t),
	}, {
		name: "datasource", path: "/datasources",
		create: func(host string) any {
			return jsonAPIBody("datasources", map[string]any{"name": uniq("rt-ds"), "privacy_score": 1, "db_source_type": "pgvector",
				"db_conn_string": "postgres://u:p@" + host + ":5432/vec", "db_name": "docs"}, &on)
		},
		write: func(_, host string, allow *bool) any {
			return jsonAPIBody("datasources", map[string]any{"db_conn_string": "postgres://u:p@" + host + ":5432/vec",
				"short_description": uniq("d")}, allow)
		},
		stored: stored(&models.Datasource{}), createID: jsonAPIID(t),
	}, {
		name: "plugin", path: "/plugins",
		create: func(host string) any {
			return map[string]any{"name": uniq("rt-plugin"), "command": "grpc://" + host + ":50051", "hook_type": "post_auth",
				"allow_internal_host": true}
		},
		write: func(_, host string, allow *bool) any {
			b := map[string]any{"command": "grpc://" + host + ":50051", "description": uniq("d")}
			if allow != nil {
				b["allow_internal_host"] = *allow
			}
			return b
		},
		stored: stored(&models.Plugin{}), createID: jsonAPIID(t),
	}}
	if config.IsEnterprise() {
		// Guardrail filters (Enterprise): the switch is in the config, which
		// every write sends whole.
		// endpoint is the connection's endpoint for host: its URL, or (ref) a
		// $SECRET/ reference to it, resolved only when the guardrail runs.
		endpoint := func(host string, ref bool) string {
			if !ref {
				return "http://" + host + ":9000/check"
			}
			name := "RT_" + strings.ReplaceAll(host, ".", "_")
			var n int64
			require.NoError(t, db.Model(&secrets.Secret{}).Where("var_name = ?", name).Count(&n).Error)
			if n == 0 {
				require.NoError(t, secrets.CreateSecret(db, &secrets.Secret{VarName: name, Value: "http://" + host + ":9000/check"}))
			}
			return "$SECRET/" + name
		}
		guardrailWith := func(ref bool) func(host string, allow bool) any {
			return func(host string, allow bool) any {
				return map[string]any{"data": map[string]any{"type": "filters", "attributes": map[string]any{
					"name": "rt-guardrail", "description": uniq("d"), "kind": "guardrail", "config": map[string]any{
						"provider": "http", "connection": map[string]any{"endpoint": endpoint(host, ref)},
						"detectors": []any{map[string]any{"name": "injection"}},
						"on_detect": "block", "allow_internal_host": allow,
					}}}}
			}
		}
		storedGuardrail := func(id string) bool {
			var f models.Filter
			require.NoError(t, db.First(&f, id).Error)
			return guardrailAllowInternalHost(f.Config)
		}
		for _, ref := range []bool{false, true} {
			guardrail := guardrailWith(ref)
			name := "guardrail"
			if ref {
				name = "guardrail secret reference"
			}
			cases = append(cases, retargetCase{
				name: name, path: "/filters", explicit: true,
				create: func(host string) any { return guardrail(host, true) },
				write: func(id, host string, allow *bool) any {
					if allow == nil { // as stored
						return guardrail(host, storedGuardrail(id))
					}
					return guardrail(host, *allow)
				},
				stored: storedGuardrail,
				createID: func(body []byte) string {
					var created struct {
						ID string `json:"id"`
					}
					require.NoError(t, json.Unmarshal(body, &created), string(body))
					return created.ID
				},
			})
		}
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := performRequest(admin, "POST", tc.path, tc.create("10.0.0.5"))
			require.Less(t, w.Code, 300, w.Body.String())
			id := tc.createID(w.Body.Bytes())
			path := tc.path + "/" + id
			require.True(t, tc.stored(id))

			// A non-admin: another edit on the same host is fine; new hosts
			// are refused, whatever the request says about the switch.
			w = performRequest(editor, "PATCH", path, tc.write(id, "10.0.0.5", nil))
			require.Less(t, w.Code, 300, "same host: %s", w.Body.String())
			assert.True(t, tc.stored(id))
			for _, allow := range []*bool{nil, &on} {
				w = performRequest(editor, "PATCH", path, tc.write(id, "10.0.0.6", allow))
				assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
				assert.Contains(t, w.Body.String(), "allow_internal_host is on")
				assert.True(t, tc.stored(id))
			}

			// An administrator who sets the switch again keeps it.
			w = performRequest(admin, "PATCH", path, tc.write(id, "10.0.0.6", &on))
			require.Less(t, w.Code, 300, w.Body.String())
			assert.True(t, tc.stored(id), "re-confirmed")

			// One who does not clears it.
			omit := (*bool)(nil)
			if tc.explicit {
				omit = &off
			}
			w = performRequest(admin, "PATCH", path, tc.write(id, "93.184.216.34", omit))
			require.Less(t, w.Code, 300, w.Body.String())
			assert.False(t, tc.stored(id), "new hosts clear the switch")

			// Switch off: a host change needs no administrator.
			w = performRequest(editor, "PATCH", path, tc.write(id, "93.184.216.35", nil))
			require.Less(t, w.Code, 300, "not exempt: %s", w.Body.String())
			assert.False(t, tc.stored(id))
		})
	}
}
