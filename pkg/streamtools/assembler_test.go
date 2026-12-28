package streamtools

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAssembler(t *testing.T) {
	var s Assembler[int]
	idx := Index{Set: true}
	first, err := s.Add(0, Index{}, Fragment{ID: "a", Name: "one", Arguments: "{"})
	require.NoError(t, err)
	first.Value = 1
	second, err := s.Add(1, idx, Fragment{ID: "b", Name: "two", Arguments: "{}"})
	require.NoError(t, err)
	second.Value = 2
	bound, err := s.Add(0, idx, Fragment{Arguments: "}"})
	require.NoError(t, err)
	require.Same(t, first, bound)
	require.Len(t, s.Calls(), 2)
	var finished []int
	s.FinishChoice(1, func(v int) { finished = append(finished, v) })
	s.FinishChoice(1, func(v int) { t.Fatal("repeated choice finish") })
	require.Equal(t, []int{2}, finished)
	next, err := s.Add(0, idx, Fragment{ID: "c", Name: "three", Arguments: "{}"})
	require.NoError(t, err)
	require.NotSame(t, first, next)
	require.Equal(t, "a", first.ID)
	require.Equal(t, "c", next.ID)
	require.Len(t, s.Calls(), 3)
}

func TestAssemblerRejectsWithoutChangingBatch(t *testing.T) {
	s := Assembler[int]{Limit: len("tool{}")}
	idx := Index{Set: true}
	first, err := s.Add(0, idx, Fragment{Name: "tool", Arguments: "{"})
	require.NoError(t, err)
	_, err = s.Add(0, idx, Fragment{Name: "other", Arguments: "}"})
	require.ErrorContains(t, err, "changed function name")
	_, err = s.Add(0, idx, Fragment{Arguments: " }"})
	require.ErrorIs(t, err, ErrTooMuchData)
	last, err := s.Add(0, idx, Fragment{Arguments: "}"})
	require.NoError(t, err)
	require.Same(t, first, last)
	require.Equal(t, "tool", last.Name)
	require.Len(t, s.Calls(), 1)
}
