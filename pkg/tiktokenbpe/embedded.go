package tiktokenbpe

import (
	_ "embed"
	"fmt"
	"path"
)

// Source, hashes and license of the files: vocab/README.md.
var (
	//go:embed vocab/o200k_base.tiktoken
	o200kBase string
	//go:embed vocab/cl100k_base.tiktoken
	cl100kBase string
)

// Embedded is a tiktoken.BpeLoader that reads the o200k_base and cl100k_base
// ranks from the binary and never uses the network or the disk. Nothing
// installs it process-wide. A binary that does not use it does not carry the
// files (5.3 MB).
type Embedded struct{}

// LoadTiktokenBpe implements tiktoken.BpeLoader. Only the file name of
// blobpath counts, so it also takes the URLs tiktoken-go uses.
func (Embedded) LoadTiktokenBpe(blobpath string) (map[string]int, error) {
	switch name := path.Base(blobpath); name {
	case "o200k_base.tiktoken":
		return parseRanks([]byte(o200kBase))
	case "cl100k_base.tiktoken":
		return parseRanks([]byte(cl100kBase))
	default:
		return nil, fmt.Errorf("tiktoken: vocabulary %q is not embedded", name)
	}
}
