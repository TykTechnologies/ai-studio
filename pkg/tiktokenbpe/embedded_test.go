package tiktokenbpe

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The embedded files are OpenAI's, unchanged: these are the hashes tiktoken
// itself checks (vocab/README.md).
func TestEmbeddedFilesAreUpstream(t *testing.T) {
	for want, contents := range map[string]string{
		"446a9538cb6c348e3516120d7c08b09f57c36495e2acfffe59a5bf8b0cfb1a2d": o200kBase,
		"223921b76ee99bde995b7ff738513eef100fb51d18c93597a113bcffe865b2a7": cl100kBase,
	} {
		sum := sha256.Sum256([]byte(contents))
		assert.Equal(t, want, hex.EncodeToString(sum[:]))
	}
}

func TestEmbeddedLoads(t *testing.T) {
	for path, want := range map[string]int{
		"o200k_base.tiktoken": 199998,
		"https://openaipublic.blob.core.windows.net/encodings/cl100k_base.tiktoken": 100256,
	} {
		ranks, err := Embedded{}.LoadTiktokenBpe(path)
		require.NoError(t, err)
		assert.Len(t, ranks, want)
	}
	_, err := Embedded{}.LoadTiktokenBpe("p50k_base.tiktoken")
	assert.Error(t, err)
}
