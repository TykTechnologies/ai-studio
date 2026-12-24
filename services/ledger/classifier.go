package ledger

import (
	"encoding/json"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/classify"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ClassifierDays is how many UTC days a ClassifierReport is about, today
// included.
const ClassifierDays = 7

// bytesPerToken is what the estimate takes a token of text for.
const bytesPerToken = 4

// ClassifierReport is what an administrator needs to choose the classifier, and
// what the chosen one did, over ClassifierDays. The numbers of blocks come from
// the daily rollups, so there are none for days without the ledger.
type ClassifierReport struct {
	Days int `json:"days"`
	// RecordedBlocks are all blocks in the ledger.
	RecordedBlocks int64 `json:"recorded_blocks"`
	// LLMs are those that can be the classifier, by name.
	LLMs []ClassifierLLM `json:"llms"`
	// UnscoredLLMs are the names of the active LLMs whose privacy score is 0,
	// which is also what one without a score has: every classifier may get
	// their content. Those in LLMs are left out.
	UnscoredLLMs []string `json:"unscored_llms"`
	// ClassifierCalls are the calls that classifiers got. The ledger has a
	// block that one placed in the category it chose, like one that a rule
	// placed there, so the calls are counted with the blocks of each LLM. A
	// block can be in both.
	ClassifierCalls int64 `json:"classifier_calls"`
	// Usage is what the calls to the LLM in the settings cost, by currency.
	Usage []ClassifierUsage `json:"usage"`
	// PrivacyBlocks were not sent as the classifier's privacy score is too
	// low, and NotAttemptedBlocks as it was busy, unavailable or sampling.
	// Neither counts blocks that a rule had placed: they stay in the rule's
	// category.
	PrivacyBlocks      int64 `json:"privacy_blocks"`
	NotAttemptedBlocks int64 `json:"not_attempted_blocks"`
}

// ClassifierLLM is an LLM that can be the classifier.
type ClassifierLLM struct {
	ID           uint   `json:"id"`
	Name         string `json:"name"`
	Vendor       string `json:"vendor"`
	Model        string `json:"model"`
	PrivacyScore int    `json:"privacy_score"`
	// Blocks are the recorded blocks that it would be asked about without
	// sampling, with the taxonomy version in the settings, and ClassifierCalls.
	// One it knows is not asked about again, so there are fewer calls.
	Blocks int64 `json:"blocks"`
	// Cost is the estimated cost of the input of a call for each of them, null
	// without a model price.
	Cost     *float64 `json:"cost"`
	Currency string   `json:"currency"`
}

// ClassifierUsage are calls to the classifier. Cost is an estimate from the
// model price, 0 without one.
type ClassifierUsage struct {
	Currency string  `json:"currency"`
	Calls    int64   `json:"calls"`
	Cost     float64 `json:"cost"`
}

// VersionInEffect is the taxonomy version that the settings mean, 0 when the
// starter taxonomy has none.
func VersionInEffect(db *gorm.DB, s models.LedgerSettings) (uint, error) {
	if s.TaxonomyVersionID != 0 {
		return s.TaxonomyVersionID, nil
	}
	var starter []models.Taxonomy
	if err := db.Where("slug = ?", contextledger.StarterTaxonomy).Limit(1).Find(&starter).Error; err != nil {
		return 0, err
	}
	if len(starter) == 0 || starter[0].CurrentVersionID == nil {
		return 0, nil
	}
	return *starter[0].CurrentVersionID, nil
}

// ReportClassifier makes the report as of now.
func ReportClassifier(db *gorm.DB, now time.Time) (out ClassifierReport, err error) {
	from := now.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1-ClassifierDays)
	out = ClassifierReport{Days: ClassifierDays, LLMs: []ClassifierLLM{}, UnscoredLLMs: []string{}, Usage: []ClassifierUsage{}}
	settings, err := Settings(db)
	if err != nil {
		return out, err
	}
	version, err := VersionInEffect(db, settings)
	if err != nil {
		return out, err
	}
	asks, err := newAsks(db, version)
	if err != nil {
		return out, err
	}

	var blocks []recorded
	if err := db.Model(&models.LedgerDailyRollup{}).Where("day >= ? AND category_id <> ?", from, contextledger.CategoryNone).
		Select("llm_id, category_id, SUM(blocks) AS blocks, SUM(bytes) AS bytes").Group("llm_id, category_id").Scan(&blocks).Error; err != nil {
		return out, err
	}
	for _, b := range blocks {
		out.RecordedBlocks += b.Blocks
		switch b.CategoryID {
		case contextledger.CategoryPrivacy:
			out.PrivacyBlocks += b.Blocks
		case contextledger.CategoryNotAttempted:
			out.NotAttemptedBlocks += b.Blocks
		}
	}

	var llms []models.LLM
	if err := db.Select("id", "name", "vendor", "default_model", "privacy_score", "active", "namespace").Order("name, id").Find(&llms).Error; err != nil {
		return out, err
	}
	scores := map[uint]int{}
	var classifiers []uint // now or before
	if settings.ClassifierLLMID != nil {
		classifiers = append(classifiers, *settings.ClassifierLLMID)
	}
	for i := range llms {
		if l := &llms[i]; l.Active {
			scores[l.ID] = l.PrivacyScore
		}
		if hasDecisionModel(&llms[i]) {
			classifiers = append(classifiers, llms[i].ID)
		}
	}
	calls := func(llms ...uint) *gorm.DB {
		return db.Model(&models.LLMChatRecord{}).
			Where("llm_id IN ? AND time_stamp >= ? AND interaction_type = ?", llms, from, models.ContextClassifierInteraction)
	}
	var asked struct{ Calls, Tokens int64 }
	if len(classifiers) > 0 {
		if err := calls(classifiers...).Select("COUNT(*) AS calls, " +
			"COALESCE(SUM(prompt_tokens + cache_write_prompt_tokens + cache_read_prompt_tokens), 0) AS tokens").Scan(&asked).Error; err != nil {
			return out, err
		}
	}
	out.ClassifierCalls = asked.Calls
	for i := range llms {
		l := &llms[i]
		if !canClassify(l) {
			if l.Active && l.PrivacyScore == 0 {
				out.UnscoredLLMs = append(out.UnscoredLLMs, l.Name)
			}
			continue
		}
		c := ClassifierLLM{ID: l.ID, Name: l.Name, Vendor: string(l.Vendor), Model: l.DefaultModel, PrivacyScore: l.PrivacyScore, Blocks: asked.Calls}
		tokens := asked.Tokens
		for _, b := range blocks {
			score, known := scores[b.LLMID]
			if question, ok := asks.about(b.CategoryID); ok && known && score <= l.PrivacyScore && b.Blocks > 0 {
				c.Blocks += b.Blocks
				tokens += b.Blocks * (question + min(b.Bytes/b.Blocks, classify.MaxText)/bytesPerToken)
			}
		}
		var price []models.ModelPrice
		if err := db.Where("model_name = ? AND vendor = ?", l.DefaultModel, string(l.Vendor)).Limit(1).Find(&price).Error; err != nil {
			return out, err
		}
		if len(price) > 0 && price[0].CPIT > 0 {
			cost := float64(tokens) * price[0].CPIT
			c.Cost, c.Currency = &cost, price[0].Currency
			if c.Currency == "" {
				c.Currency = "USD"
			}
		}
		out.LLMs = append(out.LLMs, c)
	}
	if settings.ClassifierLLMID == nil {
		return out, nil
	}
	err = calls(*settings.ClassifierLLMID).
		Select("currency, COUNT(*) AS calls, SUM(cost) / 10000.0 AS cost").Group("currency").Order("currency").Scan(&out.Usage).Error
	return out, err
}

// recorded are the blocks of a category from calls to an LLM.
type recorded struct {
	LLMID         uint
	CategoryID    contextledger.CategoryID
	Blocks, Bytes int64
}

// asks are the questions about the blocks of each category, with a taxonomy
// version.
type asks struct {
	tokens  map[contextledger.CategoryID]int64 // of the question; 0 is that about a block that was not placed
	parents map[contextledger.CategoryID]contextledger.CategoryID
}

func newAsks(db *gorm.DB, version uint) (asks, error) {
	out := asks{map[contextledger.CategoryID]int64{}, map[contextledger.CategoryID]contextledger.CategoryID{}}
	choices, err := Choices(db, version)
	if err != nil || len(choices) == 0 {
		return out, err
	}
	categories := make([]contextledger.Category, len(choices))
	for i, c := range choices {
		categories[i] = contextledger.Category{ID: c.CategoryID, Key: c.Key, Name: c.Name, Description: c.Description}
		if c.ParentID != nil {
			categories[i].Parent = *c.ParentID
			out.parents[c.CategoryID] = *c.ParentID
		}
	}
	for id, q := range classify.Questions(categories) {
		text, err := json.Marshal(q)
		if err != nil {
			return out, err
		}
		out.tokens[id] = int64(len(text)) / bytesPerToken
	}
	return out, nil
}

// about returns the size of the question about a block of this category, and
// whether there is one. An added category has what the model placed: the
// question was about the category above that a rule had chosen, or, if there is
// none about that, about a block that was not placed.
func (a asks) about(id contextledger.CategoryID) (int64, bool) {
	switch id {
	case contextledger.CategoryUnclassified, contextledger.CategoryPrivacy, contextledger.CategoryNotAttempted:
		id = 0
	default:
		added := id >= contextledger.FirstCustomCategory
		for id >= contextledger.FirstCustomCategory { // no category is part of itself
			id = a.parents[id]
		}
		if _, ok := a.tokens[id]; !ok && added {
			id = 0
		}
	}
	tokens, ok := a.tokens[id]
	return tokens, ok
}
