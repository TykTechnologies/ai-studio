// Package identityvectors runs the identity contract's conformance vectors
// (contract section 11) against whatever derives an identity context: each
// vector is an input (token claims and the issuer's configuration, or a
// request) and the context, or the refusal, it must yield.
//
// The vectors live in vectors/ (contract-v1.json holds the contract's own;
// entra-live-v11.json the Entra tokens captured live for contract v11 R3;
// r12-user-resolution.json the resolution of subjects to users, R12;
// service-tokens.json service tokens and people's tokens of Keycloak, Auth0
// and Entra, read by the generic adapter in subject mode auto, R4),
// embedded so core, enterprise and Microgateway tests share one copy. A
// test registers a Deriver per adapter it implements; Run skips a vector
// whose adapter is not registered, naming the bead that adds it.
package identityvectors

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

//go:embed vectors/*.json
var files embed.FS

// Vector is one conformance vector.
type Vector struct {
	Name string `json:"name"`
	// Provenance and Notes say where a vector came from (a live capture or
	// a document) and what it shows; information only.
	Provenance string `json:"provenance,omitempty"`
	Notes      string `json:"notes,omitempty"`
	// Claims and IssuerConfig are a token vector's input: the validated
	// token's claims and its issuer's configuration (adapter, client_claim,
	// subject_mode).
	Claims       map[string]any `json:"claims,omitempty"`
	IssuerConfig map[string]any `json:"issuer_config,omitempty"`
	// Request is a request vector's input: a credential and its headers.
	Request *Request `json:"request,omitempty"`
	// Users, when present (even empty), makes a user-resolution vector
	// (R12): the Studio users and the subjects linked to them before the
	// input arrives. The issuer configuration's jit_provisioning says
	// whether an unlinked subject gets a new user. Expect's user_id is the
	// id of the user the subject resolves to.
	Users []User `json:"users,omitempty"`
	// NewUser is the email of the user the resolution must create (just-in-
	// time provisioning), whose id no vector can know; "" when it must
	// create none.
	NewUser string `json:"new_user,omitempty"`
	// Expect is the identity context the input yields, in the contract's
	// JSON shape; only the fields it names are compared, and a null field
	// must be absent. A refusal is {"error": <code>, "http": <status>}.
	Expect map[string]any `json:"expect"`
}

// Request is a request vector's credential and headers. Credential is the
// contract's prose; CredentialType, AgentID and MayAssertSubject say the
// same in fields.
type Request struct {
	Credential       string            `json:"credential"`
	Headers          map[string]string `json:"headers,omitempty"`
	CredentialType   string            `json:"credential_type,omitempty"`
	AgentID          string            `json:"agent_id,omitempty"`
	MayAssertSubject string            `json:"may_assert_subject,omitempty"`
	App              *App              `json:"app,omitempty"`
}

// App is the App whose own secret an App key vector presents: its kind
// (models.AppKind*, "" unknown) and the Studio user it is stored with.
type App struct {
	ID     uint   `json:"id"`
	Kind   string `json:"kind,omitempty"`
	UserID uint   `json:"user_id,omitempty"`
}

// User is a Studio user of a user-resolution vector, and the subject
// linked to it: Iss and Subject, the issuer and the subject id its adapter
// yields (sub, or oid for Entra). A user with no Subject is linked to none.
type User struct {
	Iss     string `json:"iss,omitempty"`
	Subject string `json:"subject,omitempty"`
	UserID  uint   `json:"user_id"`
	Email   string `json:"email,omitempty"`
}

// Adapters: the Deriver a vector runs with.
const (
	// AdapterRequest derives a context from a request vector's credential
	// and headers.
	AdapterRequest = "request"
	// AdapterAppKey derives a context from an App's own secret (R7). The
	// proxy's tests run these vectors.
	AdapterAppKey = "app_key"
	// AdapterGeneric is the generic token adapter (R2, R4), the default for
	// a token vector with no adapter configured.
	AdapterGeneric = "generic"
	// AdapterEntra is the Entra token adapter (R3).
	AdapterEntra = "entra"
	// AdapterUser derives a user-resolution vector's context (its token or
	// request adapter's) and resolves its subject to a user (R12).
	AdapterUser = "user"
)

// enabledBy names the bead that adds each adapter, for a skipped vector.
var enabledBy = map[string]string{
	AdapterAppKey:  "the proxy package (TestAppKeyVectors)",
	AdapterGeneric: "midsommar-clean-znqr.22 (token auth adapters: R2, R4)",
	AdapterEntra:   "midsommar-clean-znqr.23 (Entra adapter: R3)",
	AdapterUser:    "midsommar-clean-znqr.27 (user tokens on the Microgateway: R12)",
}

// Adapter is the adapter v runs with.
func (v Vector) Adapter() string {
	if v.Users != nil {
		return AdapterUser
	}
	if v.Request != nil && v.Request.App != nil {
		return AdapterAppKey
	}
	if v.Request != nil {
		return AdapterRequest
	}
	if a, _ := v.IssuerConfig["adapter"].(string); a != "" {
		return a
	}
	return AdapterGeneric
}

// Deriver derives the identity context of a vector's input, or refuses it
// with an *authidentity.Error.
type Deriver func(v Vector) (*authidentity.IdentityContext, error)

// Contract returns the vectors of every file in vectors/, in file order.
func Contract() ([]Vector, error) {
	names, err := files.ReadDir("vectors")
	if err != nil {
		return nil, err
	}
	sort.Slice(names, func(i, j int) bool { return names[i].Name() < names[j].Name() })
	var all []Vector
	for _, n := range names {
		b, err := files.ReadFile("vectors/" + n.Name())
		if err != nil {
			return nil, err
		}
		var vs []Vector
		if err := json.Unmarshal(b, &vs); err != nil {
			return nil, fmt.Errorf("%s: %w", n.Name(), err)
		}
		all = append(all, vs...)
	}
	return all, nil
}

// Run checks each vector against the Deriver registered for its adapter,
// as a subtest, and skips a vector whose adapter has none.
func Run(t *testing.T, vectors []Vector, derivers map[string]Deriver) {
	t.Helper()
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			derive, ok := derivers[v.Adapter()]
			if !ok {
				t.Skipf("TODO: the %s adapter is not registered; enabled by %s", v.Adapter(), pending(v.Adapter()))
			}
			got, err := derive(v)
			if msg := Check(v, got, err); msg != "" {
				t.Error(msg)
			}
		})
	}
}

func pending(adapter string) string {
	if b, ok := enabledBy[adapter]; ok {
		return b
	}
	return "an unplanned bead"
}

// Check compares a derivation with v's expectation; it returns "" when they
// match, else what differs.
func Check(v Vector, got *authidentity.IdentityContext, err error) string {
	if code, ok := v.Expect["error"].(string); ok {
		var ie *authidentity.Error
		if !errors.As(err, &ie) {
			return fmt.Sprintf("want refusal %s, got context %v (err %v)", code, got, err)
		}
		if ie.Code != code {
			return fmt.Sprintf("want refusal %s, got %s", code, ie.Code)
		}
		if status, ok := v.Expect["http"].(float64); ok && int(status) != ie.Status() {
			return fmt.Sprintf("want HTTP %d, got %d", int(status), ie.Status())
		}
		return ""
	}
	if err != nil {
		return fmt.Sprintf("want a context, got error %v", err)
	}
	if got == nil {
		return "want a context, got nil"
	}
	b, err := json.Marshal(got)
	if err != nil {
		return fmt.Sprintf("marshal: %v", err)
	}
	var actual map[string]any
	if err := json.Unmarshal(b, &actual); err != nil {
		return fmt.Sprintf("unmarshal: %v", err)
	}
	return subset("", v.Expect, actual)
}

// subset reports where want is not contained in got: every field want
// names must match (null: absent), arrays element by element.
func subset(path string, want, got any) string {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return fmt.Sprintf("%s: want an object, got %v", or(path), got)
		}
		keys := make([]string, 0, len(w))
		for k := range w {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			p := path + "." + k
			if w[k] == nil {
				if gv, present := g[k]; present && gv != nil {
					return fmt.Sprintf("%s: want absent, got %v", p, gv)
				}
				continue
			}
			gv, present := g[k]
			if !present {
				return fmt.Sprintf("%s: want %v, absent", p, w[k])
			}
			if msg := subset(p, w[k], gv); msg != "" {
				return msg
			}
		}
		return ""
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return fmt.Sprintf("%s: want %v, got %v", or(path), w, got)
		}
		for i := range w {
			if msg := subset(fmt.Sprintf("%s[%d]", path, i), w[i], g[i]); msg != "" {
				return msg
			}
		}
		return ""
	default:
		if !reflect.DeepEqual(want, got) {
			return fmt.Sprintf("%s: want %v, got %v", or(path), want, got)
		}
		return ""
	}
}

func or(path string) string {
	if path == "" {
		return "."
	}
	return path
}
