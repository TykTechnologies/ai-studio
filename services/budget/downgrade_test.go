package budget

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// Of two budgets, in any order, one that blocks holds over one that wants a
// cheaper model; two that want one are both kept.
func TestCombine(t *testing.T) {
	of := func(action string) *Refusal {
		return &Refusal{BudgetExhaustion: models.BudgetExhaustion{Action: action}, Err: errors.New(action)}
	}
	block, one, two := of(models.BudgetActionBlock), of(models.BudgetActionDowngrade), of(models.BudgetActionDowngrade)
	plain := errors.New("several currencies")
	for name, c := range map[string]struct {
		first, next, want error
	}{
		"only one":                {nil, one, one},
		"blocks, then switches":   {block, one, block},
		"switches, then blocks":   {one, block, block},
		"no budget, then switch":  {plain, one, plain},
		"switch, then no budget":  {one, plain, plain},
		"both switch":             {one, two, Refusals{one, two}},
		"two switch, then blocks": {Refusals{one, two}, block, block},
		"a third one switches":    {Refusals{one, two}, one, Refusals{one, two, one}},
	} {
		assert.Equal(t, c.want, Combine(c.first, c.next), name)
	}
}
