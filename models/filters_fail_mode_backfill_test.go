package models

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Response guardrails stored without a fail mode keep failing open after
// the default became closed (E-M3); nothing else is touched.
func TestBackfillResponseGuardrailFailMode(t *testing.T) {
	db := openPrivateMemoryDB(t, &gorm.Config{})
	if err := db.AutoMigrate(&Filter{}); err != nil {
		t.Fatal(err)
	}
	mk := func(name, kind string, response bool, cfg JSONMap) *Filter {
		f := &Filter{Name: name, Kind: kind, ResponseFilter: response, Config: cfg}
		if err := db.Create(f).Error; err != nil {
			t.Fatal(err)
		}
		return f
	}
	legacy := mk("legacy-response", FilterKindGuardrail, true, JSONMap{"provider": "builtin", "on_detect": "block"})
	closed := mk("closed-response", FilterKindGuardrail, true, JSONMap{"provider": "builtin", "fail_mode": "closed"})
	request := mk("legacy-request", FilterKindGuardrail, false, JSONMap{"provider": "builtin"})
	script := mk("script-response", FilterKindScript, true, JSONMap{"x": "y"})
	deleted := mk("deleted-response", FilterKindGuardrail, true, JSONMap{"provider": "builtin"})
	if err := db.Delete(deleted).Error; err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ { // runs every start: the second run changes nothing
		if err := BackfillResponseGuardrailFailMode(db); err != nil {
			t.Fatalf("BackfillResponseGuardrailFailMode() error = %v", err)
		}
	}

	want := map[uint]any{legacy.ID: "open", closed.ID: "closed", request.ID: nil, script.ID: nil, deleted.ID: "open"}
	var rows []Filter
	if err := db.Unscoped().Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(want) {
		t.Fatalf("got %d rows, want %d", len(rows), len(want))
	}
	for _, f := range rows {
		if got := f.Config["fail_mode"]; got != want[f.ID] {
			t.Errorf("%s: fail_mode = %v, want %v", f.Name, got, want[f.ID])
		}
	}
	var lg Filter
	db.First(&lg, legacy.ID)
	if lg.Config["provider"] != "builtin" || lg.Config["on_detect"] != "block" {
		t.Errorf("legacy config lost keys: %v", lg.Config)
	}
}
