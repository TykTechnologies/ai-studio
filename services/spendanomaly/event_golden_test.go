package spendanomaly

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The v1 contract is frozen: testdata/cost_anomaly_v<N>.golden.json records,
// for schema_version N, the payload's field paths with their Go types and
// the SHA-256 of the embedded schema. Changing EventV1 or the schema without
// a new schema_version fails here. UPDATE_SPEND_EVENT_GOLDEN=1 writes the
// golden of a new version, and never rewrites an existing one: a payload
// change needs SchemaVersion bumped (and a new schema file) first.

type eventGolden struct {
	SchemaVersion int      `json:"schema_version"`
	SchemaSHA256  string   `json:"schema_sha256"`
	Fields        []string `json:"fields"`
}

// eventFieldPaths lists every json path of typ with its Go type
// ("scope.id uint"); slices add [] and pointers *.
func eventFieldPaths(prefix string, typ reflect.Type) []string {
	var out []string
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		path := prefix + name
		if opts != "" {
			path += "," + opts
		}
		ft, kind := f.Type, ""
		for ft.Kind() == reflect.Ptr || ft.Kind() == reflect.Slice {
			if ft.Kind() == reflect.Slice {
				kind += "[]"
			} else {
				kind += "*"
			}
			ft = ft.Elem()
		}
		out = append(out, path+" "+kind+ft.String())
		if ft.Kind() == reflect.Struct && ft != timeType {
			out = append(out, eventFieldPaths(prefix+name+".", ft)...)
		}
	}
	sort.Strings(out)
	return out
}

func currentEventGolden() eventGolden {
	sum := sha256.Sum256(SchemaV1)
	return eventGolden{
		SchemaVersion: SchemaVersion,
		SchemaSHA256:  hex.EncodeToString(sum[:]),
		Fields:        eventFieldPaths("", reflect.TypeOf(EventV1{})),
	}
}

func TestEventContractFrozenPerSchemaVersion(t *testing.T) {
	got := currentEventGolden()
	path := filepath.Join("testdata", fmt.Sprintf("cost_anomaly_v%d.golden.json", got.SchemaVersion))
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) && os.Getenv("UPDATE_SPEND_EVENT_GOLDEN") != "" {
		out, err := json.MarshalIndent(got, "", "  ")
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll("testdata", 0o755))
		require.NoError(t, os.WriteFile(path, append(out, '\n'), 0o644))
		t.Logf("wrote %s", path)
		return
	}
	require.NoError(t, err, "no golden for schema_version %d: run with UPDATE_SPEND_EVENT_GOLDEN=1 to record it", got.SchemaVersion)
	var want eventGolden
	require.NoError(t, json.Unmarshal(b, &want))
	require.Equal(t, want, got,
		"the cost.anomaly payload or schema changed under schema_version %d: published versions are frozen, so bump SchemaVersion, "+
			"add the new schema, and record its golden with UPDATE_SPEND_EVENT_GOLDEN=1", got.SchemaVersion)
}
