package models

import (
	"context"
	"reflect"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/schema"
)

// A sum that is added to repository_usage_daily has to be read, stored and added
// up too.
func TestRepositorySums(t *testing.T) {
	table, err := schema.Parse(&RepositoryUsageDaily{}, &sync.Map{}, schema.NamingStrategy{})
	require.NoError(t, err)
	var one RepositoryUsageDaily
	var columns, sums []string
	for _, f := range table.Fields {
		if !f.PrimaryKey {
			columns = append(columns, f.DBName)
			require.NoError(t, f.Set(context.Background(), reflect.ValueOf(&one).Elem(), 1))
		}
	}
	for _, s := range repositorySums {
		sums = append(sums, s.Column)
		assert.NotEmpty(t, s.Record, s.Column)
	}
	assert.ElementsMatch(t, columns, sums)
	two := one
	two.add(&one)
	for _, f := range table.Fields {
		if !f.PrimaryKey {
			v, _ := f.ValueOf(context.Background(), reflect.ValueOf(&two).Elem())
			assert.EqualValues(t, 2, v, f.DBName)
		}
	}
}
