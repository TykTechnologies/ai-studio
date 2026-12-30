package models_test

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
)

func TestUsageDimensions_Hash(t *testing.T) {
	seen := map[string]string{(&models.UsageDimensions{}).Hash(): "all NULL"}
	add := func(what string, d models.UsageDimensions) {
		t.Helper()
		h := d.Hash()
		if other, ok := seen[h]; ok {
			t.Errorf("%s has the hash of %s", what, other)
		}
		seen[h] = what
	}
	// Every dimension counts, and its empty value is not NULL.
	typ := reflect.TypeFor[models.UsageDimensions]()
	for i := range typ.NumField() {
		var d models.UsageDimensions
		field := reflect.ValueOf(&d).Elem().Field(i)
		field.Set(reflect.New(typ.Field(i).Type.Elem()))
		add(typ.Field(i).Name+" empty", d)
		switch v := field.Elem(); v.Kind() {
		case reflect.Uint:
			v.SetUint(7)
		case reflect.String:
			v.SetString("x")
		default:
			t.Fatalf("%s: no value for a %s", typ.Field(i).Name, v.Kind())
		}
		add(typ.Field(i).Name+" set", d)
	}
	// Values don't run into the ones beside them.
	p := func(s string) *string { return &s }
	add("ab, c", models.UsageDimensions{Vendor: p("ab"), Name: p("c")})
	add("a, bc", models.UsageDimensions{Vendor: p("a"), Name: p("bc")})
	add("-, NULL", models.UsageDimensions{Vendor: p("-")})

	// Stored rows are found by it.
	n := uint(12)
	assert.Equal(t, "57a8cc34987638a97bcbbb7fcc923a7864e09c115e9dd3e747d5272bc4cfe0d3", (&models.UsageDimensions{AppID: &n, Vendor: p("openai"), Currency: p("")}).Hash())
}

// A query for chat records can read the summaries: the columns they share have
// the same names.
func TestUsageDaily_ColumnsOfChatRecords(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, db.AutoMigrate(&models.LLMChatRecord{}))
	own := map[string]bool{
		"day": true, "dimension_hash": true, "requests": true, "answered_requests": true, "answered_questions": true,
		"prompt_cost": true, "response_cost": true, "cache_write_cost": true, "cache_read_cost": true, "first_at": true, "last_at": true,
	}
	columns, err := db.Migrator().ColumnTypes(&models.UsageDaily{})
	require.NoError(t, err)
	require.NotEmpty(t, columns)
	for _, c := range columns {
		if !own[c.Name()] {
			assert.True(t, db.Migrator().HasColumn(&models.LLMChatRecord{}, c.Name()), c.Name())
		}
	}
}
