package costmodel

import (
	"cmp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/pkoukk/tiktoken-go"

	"github.com/TykTechnologies/midsommar/v2/guardrails/segments"
	"github.com/TykTechnologies/midsommar/v2/pkg/tiktokenbpe"
)

// Estimator names, as reported by Estimator.Name.
const (
	EstimatorO200k  = "o200k_base"
	EstimatorCL100k = "cl100k_base"
	EstimatorChars  = "chars"
)

// charsPerToken is the ratio used for vendors without a public tokenizer.
var charsPerToken = map[string]float64{
	segments.FormatAnthropic: 3.5,
	segments.FormatBedrock:   3.5,
	segments.FormatGoogleAI:  4.0,
	segments.FormatVertex:    4.0,
}

const defaultCharsPerToken = 4.0

// Estimator counts tokens for one model, either with an OpenAI BPE vocabulary
// or, for vendors whose tokenizers are not public, with a
// characters-per-token ratio. It is safe for concurrent use.
type Estimator struct {
	name  string
	enc   *tiktoken.Tiktoken
	ratio float64
}

// Name is the vocabulary the counts come from, or EstimatorChars.
func (e *Estimator) Name() string { return e.name }

// Count returns the estimated tokens of s.
//
// With a BPE vocabulary it encodes the text, which is slow and allocates
// many times its size: keep it off the request path.
func (e *Estimator) Count(s string) int {
	if s == "" {
		return 0
	}
	if e.enc != nil {
		return len(e.enc.EncodeOrdinary(s))
	}
	return max(int(float64(utf8.RuneCountInString(s))/cmp.Or(e.ratio, defaultCharsPerToken)+0.5), 1)
}

// EstimatorFor picks the estimator for a request in format to model. The
// model may be empty. An OpenAI format or an OpenAI model name selects a BPE
// vocabulary, so any other model behind an OpenAI-compatible endpoint is
// counted with o200k_base, as in the plugin. If the vocabulary cannot be
// loaded it falls back to the character ratio, which Name shows.
func EstimatorFor(format, model string) *Estimator {
	format = strings.ToLower(format)
	m := strings.ToLower(model)
	if i := strings.LastIndexByte(m, '/'); i >= 0 {
		m = m[i+1:]
	}
	if openAIFamily(format, m) {
		name := EstimatorO200k
		if strings.HasPrefix(m, "gpt-3.5") || strings.HasPrefix(m, "gpt-4-") || m == "gpt-4" || strings.HasPrefix(m, "text-embedding") {
			name = EstimatorCL100k
		}
		if enc := encodings[name](); enc != nil {
			return &Estimator{name: name, enc: enc}
		}
	}
	ratio, ok := charsPerToken[format]
	if !ok {
		ratio = defaultCharsPerToken
	}
	return &Estimator{name: EstimatorChars, ratio: ratio}
}

func openAIFamily(format, model string) bool {
	if strings.HasPrefix(format, "openai") {
		return true
	}
	for _, p := range []string{"gpt-", "o1", "o3", "o4", "codex", "chatgpt"} {
		if strings.HasPrefix(model, p) {
			return true
		}
	}
	return false
}

// The split patterns of the two vocabularies, as in tiktoken-go. Its
// GetEncoding would supply them, but only together with its process-wide
// loader, which downloads the vocabulary and which other packages share.
const (
	o200kPattern = `[^\r\n\p{L}\p{N}]?[\p{Lu}\p{Lt}\p{Lm}\p{Lo}\p{M}]*[\p{Ll}\p{Lm}\p{Lo}\p{M}]+(?i:'s|'t|'re|'ve|'m|'ll|'d)?` +
		`|[^\r\n\p{L}\p{N}]?[\p{Lu}\p{Lt}\p{Lm}\p{Lo}\p{M}]+[\p{Ll}\p{Lm}\p{Lo}\p{M}]*(?i:'s|'t|'re|'ve|'m|'ll|'d)?` +
		`|\p{N}{1,3}| ?[^\s\p{L}\p{N}]+[\r\n/]*|\s*[\r\n]+|\s+(?!\S)|\s+`
	cl100kPattern = `(?i:'s|'t|'re|'ve|'m|'ll|'d)|[^\r\n\p{L}\p{N}]?\p{L}+|\p{N}{1,3}| ?[^\s\p{L}\p{N}]+[\r\n]*|\s*[\r\n]+|\s+(?!\S)|\s+`
)

var encodings = map[string]func() *tiktoken.Tiktoken{
	EstimatorO200k:  sync.OnceValue(func() *tiktoken.Tiktoken { return newEncoding(EstimatorO200k, o200kPattern) }),
	EstimatorCL100k: sync.OnceValue(func() *tiktoken.Tiktoken { return newEncoding(EstimatorCL100k, cl100kPattern) }),
}

// newEncoding builds the encoding from the embedded ranks, without the
// network; nil if that fails. It has no special tokens, as Count encodes text
// only.
func newEncoding(name, pattern string) *tiktoken.Tiktoken {
	ranks, err := tiktokenbpe.Embedded{}.LoadTiktokenBpe(name + ".tiktoken")
	if err != nil {
		return nil
	}
	bpe, err := tiktoken.NewCoreBPE(ranks, map[string]int{}, pattern)
	if err != nil {
		return nil
	}
	return tiktoken.NewTiktoken(bpe, &tiktoken.Encoding{Name: name, PatStr: pattern, MergeableRanks: ranks}, map[string]any{})
}
