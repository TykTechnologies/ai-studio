package models

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/pwhash"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

var HashPassword func(password string) (string, error) = hashPassword
var IsPasswordValid func(password, original string) bool = isPasswordValid

// PasswordHashCost returns the bcrypt cost that password and client-secret
// hashes are created with in standard builds (pkg/pwhash owns it). It is
// bcrypt.DefaultCost in every binary; only a test binary can lower it,
// through UseMinPasswordCostForTests.
func PasswordHashCost() int { return pwhash.BcryptCost() }

// UseMinPasswordCostForTests lowers the bcrypt cost to bcrypt.MinCost. One
// DefaultCost hash takes ~0.8 s under -race, and most test harnesses create a
// user. Verification reads the cost from the hash itself, so tests that check
// a hash still pass. It panics outside a test binary, so production can never
// lower the cost. (PBKDF2 hashes, written in FIPS mode, already use a low
// iteration count in test binaries.)
func UseMinPasswordCostForTests() {
	if !testing.Testing() {
		panic("models.UseMinPasswordCostForTests called outside a test binary")
	}
	pwhash.UseMinBcryptCostForTests()
}

// hashPassword hashes with bcrypt in standard builds and PBKDF2-HMAC-SHA256
// in FIPS 140-3 mode (pkg/pwhash).
func hashPassword(password string) (string, error) {
	return pwhash.Hash(password)
}

// isPasswordValid accepts either hash format in every build.
func isPasswordValid(password, original string) bool {
	return pwhash.Verify(password, original)
}

// JSONMap is a custom type for map[string]interface{} to implement sql.Scanner and driver.Valuer
type JSONMap map[string]interface{}

// Implement the sql.Scanner interface for JSONMap
func (j *JSONMap) Scan(value interface{}) error {
	return JSONScan(value, j)
}

// Implement the driver.Valuer interface for JSONMap
func (j JSONMap) Value() (driver.Value, error) {
	return JSONValue(j)
}

// StringMap is a custom type for map[string]string to implement sql.Scanner and driver.Valuer
type StringMap map[string]string

// Implement the sql.Scanner interface for StringMap
func (s *StringMap) Scan(value interface{}) error {
	return JSONScan(value, s)
}

// Implement the driver.Valuer interface for StringMap
func (s StringMap) Value() (driver.Value, error) {
	return JSONValue(s)
}

// JSONValue is a helper function for implementing driver.Valuer for JSON types
func JSONValue(v interface{}) (driver.Value, error) {
	if v == nil {
		return nil, nil
	}

	jsonData, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}

	return string(jsonData), nil
}

// JSONScan is a helper function for implementing sql.Scanner for JSON types
func JSONScan(value, dest interface{}) error {
	switch v := value.(type) {
	case []byte:
		if err := json.Unmarshal(v, dest); err != nil {
			return fmt.Errorf("failed to unmarshal JSON value: %v", err)
		}
	case string:
		if err := json.Unmarshal([]byte(v), dest); err != nil {
			return fmt.Errorf("failed to unmarshal JSON value: %v", err)
		}
	default:
		return fmt.Errorf("failed to unmarshal JSON value: %v", value)
	}

	return nil
}

func SameIDs(a, b []uint) bool {
	if len(a) != len(b) {
		return false
	}

	count := make(map[uint]int)
	for _, id := range a {
		count[id]++
	}

	for _, id := range b {
		count[id]--
	}

	for id := range count {
		if count[id] != 0 {
			return false
		}
	}

	return true
}

// ErrInvalidSort is returned by a list for a sort its Sortable does not
// name; the API answers it with 400.
var ErrInvalidSort = errors.New("invalid sort")

// Sortable is a list's sort whitelist: the sort names it accepts and the
// column of Table each orders by. The sort value reaches ORDER BY, which
// gorm does not parameterise, so nothing outside the list gets there.
type Sortable struct {
	Table   string
	Columns map[string]string
}

// sortableColumns builds a Sortable whose names are its columns.
func sortableColumns(table string, columns ...string) Sortable {
	s := Sortable{Table: table, Columns: make(map[string]string, len(columns))}
	for _, c := range columns {
		s.Columns[c] = c
	}
	return s
}

// The sorts of the group, user and SSO profile lists. profile_type and
// provider_type are the SSO list's names for action_type and
// selected_provider_type.
var (
	GroupSortable   = sortableColumns("groups", "id", "name", "created_at", "updated_at")
	UserSortable    = sortableColumns("users", "id", "name", "email", "email_verified", "auth_source", "disabled", "is_admin", "account_type", "created_at", "updated_at")
	ProfileSortable = func() Sortable {
		s := sortableColumns("profiles", "id", "name", "profile_id", "org_id", "created_at", "updated_at")
		s.Columns["profile_type"] = "action_type"
		s.Columns["provider_type"] = "selected_provider_type"
		return s
	}()
)

// Order returns the ORDER BY clause for sort: one of the Sortable's names,
// with an optional leading '-' for descending, qualified with its table,
// then id so tied rows page stably. Empty sorts by id; any other value is
// ErrInvalidSort.
func (s Sortable) Order(sortParam string) (string, error) {
	id := s.Table + ".id"
	if sortParam == "" {
		return id + " ASC", nil
	}
	name, direction := sortParam, "ASC"
	if name[0] == '-' {
		name, direction = name[1:], "DESC"
	}
	column, ok := s.Columns[name]
	if !ok {
		names := make([]string, 0, len(s.Columns))
		for n := range s.Columns {
			names = append(names, n)
		}
		sort.Strings(names)
		return "", fmt.Errorf("%w: sort must be one of %s, with an optional leading - for descending", ErrInvalidSort, strings.Join(names, ", "))
	}
	if column == "id" {
		return id + " " + direction, nil
	}
	return s.Table + "." + column + " " + direction + ", " + id + " ASC", nil
}

// PaginateAndSort orders query by sort (checked against sortable) and
// pages it.
func PaginateAndSort(query *gorm.DB, pageSize int, pageNumber int, skipPagination bool, sort string, sortable Sortable) (*gorm.DB, int64, int, error) {
	var totalCount int64

	order, err := sortable.Order(sort)
	if err != nil {
		return nil, 0, 0, err
	}
	query = query.Order(order)

	if err := query.Count(&totalCount).Error; err != nil {
		return nil, 0, 0, err
	}

	var totalPages int
	if pageSize > 0 {
		totalPages = int(totalCount) / pageSize
		if int(totalCount)%pageSize != 0 {
			totalPages++
		}
	}

	if !skipPagination && pageSize > 0 {
		offset := (pageNumber - 1) * pageSize
		query = query.Offset(offset).Limit(pageSize)
	}

	return query, totalCount, totalPages, nil
}
