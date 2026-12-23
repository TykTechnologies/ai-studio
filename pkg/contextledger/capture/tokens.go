package capture

import (
	"fmt"
	"slices"

	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
)

// The vendor reports totals only. What a call added to the call before it is
// the difference of two totals, so it is exact; where that covers several
// blocks, they share it by their bytes, and their rows are marked apportioned.
// Either way the tokens of a call's blocks, the kept ones included, add up to
// its totals.

// share is the tokens of a block.
type share struct {
	tokens      int64
	apportioned bool
}

// divide shares total out by weight. The parts add up to it. Without any
// weight they are equal.
func divide(total int64, weights []int64) []share {
	var sum, upTo, given int64
	for _, w := range weights {
		sum += w
	}
	if sum == 0 {
		weights = slices.Repeat([]int64{1}, len(weights))
		sum = int64(len(weights))
	}
	out := make([]share, len(weights))
	for i, w := range weights {
		upTo += w
		part := total * upTo / sum // megabytes times 31 bits of tokens (recordLedgerCall): no overflow
		out[i] = share{part - given, true}
		given = part
	}
	return out
}

// weights are what blocks weigh in divide: their bytes. Those of encrypted
// reasoning say nothing about its tokens.
func weights(format string, blocks []contextledger.Block) []int64 {
	sealed := format == contextledger.FormatAnthropic || format == contextledger.FormatOpenAIResponses
	out := make([]int64, len(blocks))
	for i, b := range blocks {
		if !sealed || b.Kind != contextledger.KindReasoning || b.Form != contextledger.FormText {
			out[i] = int64(len(b.Body))
		}
	}
	return out
}

// outputShares divides the output tokens over the blocks of a response.
// reasoning is how many of them were reasoning, nil when the vendor did not
// say. Tokens without a block, such as reasoning the vendor keeps to itself,
// get an empty one, so it returns the blocks as well.
func outputShares(format string, blocks []contextledger.Block, total int64, reasoning *int64) ([]contextledger.Block, []share) {
	var thoughts, others []int // indexes
	var bytes int64
	for i, b := range blocks {
		if b.Kind == contextledger.KindReasoning {
			thoughts = append(thoughts, i)
		} else {
			others = append(others, i)
			bytes += int64(len(b.Body))
		}
	}
	known := reasoning != nil
	var thought int64
	switch {
	case known:
		thought = min(max(*reasoning, 0), total)
	case len(thoughts) > 0:
		// A token is about four bytes; what the rest does not explain was
		// reasoning.
		thought = max(total-(bytes+3)/4, 0)
	}
	blocks = slices.Clone(blocks)
	empty := func(kind contextledger.Kind) int {
		blocks = append(blocks, contextledger.Block{Kind: kind, Role: contextledger.RoleAssistant, Form: contextledger.FormText})
		return len(blocks) - 1
	}
	if thought > 0 && len(thoughts) == 0 {
		thoughts = append(thoughts, empty(contextledger.KindReasoning))
	}
	if total > thought && len(others) == 0 {
		others = append(others, empty(contextledger.KindText))
	}
	out, all := make([]share, len(blocks)), weights(format, blocks)
	give := func(total int64, to []int) {
		w := make([]int64, len(to))
		for i, block := range to {
			w[i] = all[block]
		}
		for i, s := range divide(total, w) {
			s.apportioned = len(to) > 1 || !known && len(thoughts) > 0
			out[to[i]] = s
		}
	}
	give(thought, thoughts)
	give(total-thought, others)
	return blocks, out
}

// inputShares divides total, the tokens a request has more than its kept
// blocks, over the blocks it added. parent is the call it adds them to when
// nothing else could have changed its tokens, else nil. fps are the blocks'
// fingerprints.
func inputShares(format string, blocks []contextledger.Block, fps []contextledger.Hash, total int64, parent *head) []share {
	w := weights(format, blocks)
	if parent == nil {
		return divide(total, w)
	}
	// The parent's answer comes back first. It took as many tokens as the vendor
	// said it had.
	out, exact := echo(parent.output, fps)
	n, rest := len(out), total
	var thought int64
	for i, s := range out {
		rest -= s.tokens
		if blocks[i].Kind == contextledger.KindReasoning {
			thought += s.tokens
		}
	}
	switch {
	case n == len(blocks) && rest == 0:
		return out
	case n < len(blocks) && rest > 0:
		out = append(out, divide(rest, w[n:])...)
		if len(blocks) == n+1 {
			out[n].apportioned = !exact
		}
		return out
	case n < len(blocks) && rest+thought > 0:
		// Nothing is left for the new blocks, so the vendor did not count the
		// reasoning that came back.
		for i := range out {
			if blocks[i].Kind == contextledger.KindReasoning {
				out[i] = share{0, true}
			}
		}
		return append(out, divide(rest+thought, w[n:])...)
	}
	return divide(total, w)
}

// echo are the tokens of the blocks at the start of fps that are the answer
// output, none unless all of it is there. Harnesses leave out reasoning. The sum
// is exact unless they left out a block whose tokens are not.
func echo(output []outputBlock, fps []contextledger.Hash) (out []share, exact bool) {
	exact = true
	for _, o := range output {
		switch {
		case len(out) < len(fps) && fps[len(out)] == o.fingerprint:
			out = append(out, o.share)
		case !o.optional:
			return nil, true
		case o.apportioned:
			exact = false
		}
	}
	return out, exact
}

// forgets reports whether the vendor may have left earlier reasoning out of its
// count: it can once the user speaks again. The difference to the call before
// is then not only what was added.
func forgets(messages []contextledger.Block, kept int) bool {
	isReasoning := func(b contextledger.Block) bool { return b.Kind == contextledger.KindReasoning }
	isUser := func(b contextledger.Block) bool {
		return b.Kind == contextledger.KindText && b.Role == contextledger.RoleUser
	}
	return slices.ContainsFunc(messages, isReasoning) && slices.ContainsFunc(messages[kept:], isUser)
}

// inputTokens sets the tokens of the input rows of e, total in all, and notes
// them in next. The first statics rows are static blocks.
func inputTokens(e *Entry, next *head, from base, messages []contextledger.Block, statics int, fps []contextledger.Hash, total int64) error {
	if len(e.Blocks) == 0 && total > 0 {
		return fmt.Errorf("%w: input tokens without a block", contextledger.ErrNotCovered)
	}
	blocks := make([]contextledger.Block, len(e.Blocks))
	for i := range e.Blocks {
		blocks[i] = e.Blocks[i].Content
	}
	parent := from.parent
	if parent != nil && (from.static != parent || from.kept < len(parent.chain) || !from.meta || parent.settings != next.settings) {
		parent = nil // more than the messages changed
	}
	shares := inputShares(e.Call.WireFormat, blocks, fps, total, parent)
	only := from.parent == nil && len(blocks) == 1
	exact := only || parent != nil && !forgets(messages, from.kept)
	var sum int64
	if from.kept > 0 {
		sum = next.messageTokens[from.kept-1]
	}
	for i, s := range shares {
		row := &e.Blocks[i]
		row.Tokens = int(s.tokens)
		row.Apportioned = s.apportioned && !only || !exact
		switch {
		case i >= statics:
			sum += s.tokens
			next.messageTokens = append(next.messageTokens, sum)
		case row.Kind == contextledger.KindClientMeta:
			next.metaTokens += s.tokens
		default:
			next.staticTokens += s.tokens
		}
	}
	return nil
}
