package contextledger

import "slices"

// CacheSplit is how the tokens of a block were charged.
type CacheSplit struct{ Read, Write, Uncached int64 }

// SplitCache divides the tokens of a call's input blocks over what the vendor
// read from its cache, wrote to it and did neither with. The blocks are in the
// order the vendor sees them (tools, system prompt, messages): its cache holds
// a prefix, so what was read comes first and what was written follows. The
// splits add up to each block's tokens, and to read and write when the tokens
// are the call's. They are written over buf, which can be nil.
func SplitCache(buf []CacheSplit, tokens []int64, read, write int64) []CacheSplit {
	out := slices.Grow(buf[:0], len(tokens))[:len(tokens)]
	for i, n := range tokens {
		s := &out[i]
		s.Read = min(n, read)
		s.Write = min(n-s.Read, write)
		s.Uncached = n - s.Read - s.Write
		read, write = read-s.Read, write-s.Write
	}
	return out
}
