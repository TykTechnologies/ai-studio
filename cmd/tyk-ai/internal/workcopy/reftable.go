package workcopy

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"path/filepath"
	"slices"
	"strings"
)

// maxTables is how many files the branches of a repository can be in. Git merges
// them long before.
const maxTables = 1000

// tableRef returns what the reference name is in the reftables in dir, as in a
// file of its own: a hash, "ref: " and another name, or "". Newer tables, which
// are last in the list, go before older ones.
// The format is in git's Documentation/technical/reftable.
func tableRef(ctx context.Context, dir, name string) string {
	raw, err := read(filepath.Join(dir, "tables.list"))
	if err != nil {
		return ""
	}
	tables := strings.Fields(string(raw))
	if len(tables) > maxTables {
		return ""
	}
	for _, table := range slices.Backward(tables) {
		if filepath.Base(table) != table || ctx.Err() != nil {
			return ""
		}
		raw, err := read(filepath.Join(dir, table))
		if err != nil {
			return ""
		}
		if value, found := findRef(raw, name); found {
			return value
		}
	}
	return ""
}

// findRef looks for name in a reftable. A reference that is deleted there is found
// without a value.
func findRef(table []byte, name string) (value string, found bool) {
	header, hashSize := 24, 20
	if len(table) < 28 || string(table[:4]) != "REFT" {
		return "", false
	}
	if table[4] == 2 {
		header = 28
		if string(table[24:28]) == "s256" {
			hashSize = 32
		}
	}
	blockSize := uint24(table[5:])
	for start := 0; start < len(table); {
		at := start
		if start == 0 {
			at = header // the first block has the table's header in it
		}
		if at+4 > len(table) || table[at] != 'r' {
			return "", false
		}
		end := start + uint24(table[at+1:])
		if end > len(table) || end < at+6 {
			return "", false
		}
		// At the end are the places of some records, and how many.
		records := end - 2 - 3*int(binary.BigEndian.Uint16(table[end-2:]))
		if records < at+4 {
			return "", false
		}
		r := &reader{rest: table[at+4 : records]}
		for last := ""; len(r.rest) > 0; {
			prefix, kind := r.varint(), r.varint()
			suffix := string(r.take(kind >> 3))
			if r.failed || prefix > uint64(len(last)) {
				return "", false
			}
			last = last[:prefix] + suffix
			r.varint() // when it was changed
			switch kind & 7 {
			case 0:
				value = ""
			case 1:
				value = hex.EncodeToString(r.take(uint64(hashSize)))
			case 2: // a tag, and what it is of
				value = hex.EncodeToString(r.take(uint64(hashSize)))
				r.take(uint64(hashSize))
			case 3:
				value = "ref: " + string(r.take(r.varint()))
			default:
				return "", false
			}
			if r.failed || last > name {
				return "", false
			}
			if last == name {
				return value, true
			}
		}
		if blockSize > 0 && end < start+blockSize {
			end = start + blockSize
		}
		start = end
	}
	return "", false
}

func uint24(b []byte) int { return int(b[0])<<16 | int(b[1])<<8 | int(b[2]) }

// reader reads a table or a message. After a value that is not all there, failed
// is set, and there is nothing more.
type reader struct {
	rest   []byte
	failed bool
}

func (r *reader) take(n uint64) []byte {
	if n > uint64(len(r.rest)) {
		r.rest, r.failed = nil, true
		return nil
	}
	out := r.rest[:n]
	r.rest = r.rest[n:]
	return out
}

// varint reads a number as git writes it.
func (r *reader) varint() uint64 {
	var v uint64
	for i := 0; i < 10; i++ {
		b := r.take(1)
		if r.failed {
			return 0
		}
		if i > 0 {
			v = (v + 1) << 7
		}
		v |= uint64(b[0] & 0x7f)
		if b[0]&0x80 == 0 {
			return v
		}
	}
	r.rest, r.failed = nil, true
	return 0
}
