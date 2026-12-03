package cli

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Tables show a budget with its period (TAS-46); none is monthly.
func TestBudgetLabel(t *testing.T) {
	assert.Equal(t, "$100 weekly", budgetLabel(100.0, "weekly"))
	assert.Equal(t, "$5 daily", budgetLabel(5.0, "daily"))
	assert.Equal(t, "$50 monthly", budgetLabel(50.0, ""))
	assert.Equal(t, "unlimited", budgetLabel(0.0, "weekly"))
	assert.Equal(t, "unlimited", budgetLabel(nil, nil))
}
