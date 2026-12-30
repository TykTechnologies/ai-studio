package models

import (
	"cmp"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// What coding agents spent per repository and revision (TAS-114, both
// editions). Repositories and revisions are what the clients said.

const (
	// MaxDailyRepositories is how many repositories repository_usage_daily keeps
	// apart for one day. Clients name them and the rows are kept for good, so the
	// rest, those that cost least, are summed as OtherRepositories.
	MaxDailyRepositories = 10000
	// OtherRepositories is the RepositoryID of that sum, and of the calls whose
	// repository is not stored any more.
	OtherRepositories = 0
)

// repositoryCallSQL is which records count for a repository: the agents' calls,
// as in SessionUsages.
var repositoryCallSQL = "llm_chat_records.vcs_repository_id IS NOT NULL AND " + NotOwnCallSQL("llm_chat_records.")

// repositoryUsageSQL are the sums of chat records in the columns of
// RepositoryUsageDaily. A currency can be any text in a record.
const repositoryUsageSQL = `llm_chat_records.vcs_repository_id AS repository_id, SUBSTR(COALESCE(NULLIF(llm_chat_records.currency, ''), 'USD'), 1, 8) AS currency,
	COUNT(*) AS requests,
	COALESCE(SUM(llm_chat_records.prompt_tokens), 0) AS prompt_tokens,
	COALESCE(SUM(llm_chat_records.response_tokens), 0) AS response_tokens,
	COALESCE(SUM(llm_chat_records.total_tokens), 0) AS total_tokens,
	COALESCE(SUM(llm_chat_records.cache_write_prompt_tokens), 0) AS cache_write_prompt_tokens,
	COALESCE(SUM(llm_chat_records.cache_write_1h_prompt_tokens), 0) AS cache_write_1h_prompt_tokens,
	COALESCE(SUM(llm_chat_records.cache_read_prompt_tokens), 0) AS cache_read_prompt_tokens,
	COALESCE(SUM(llm_chat_records.cost), 0) AS cost`

// add adds the usage of o.
func (r *RepositoryUsageDaily) add(o *RepositoryUsageDaily) {
	r.Requests += o.Requests
	r.PromptTokens += o.PromptTokens
	r.ResponseTokens += o.ResponseTokens
	r.TotalTokens += o.TotalTokens
	r.CacheWritePromptTokens += o.CacheWritePromptTokens
	r.CacheWrite1hPromptTokens += o.CacheWrite1hPromptTokens
	r.CacheReadPromptTokens += o.CacheReadPromptTokens
	r.Cost += o.Cost
}

// SummariseRepositories sums the chat records that q selects, per UTC day,
// repository and currency. q names columns with their table.
func SummariseRepositories(q *gorm.DB) ([]RepositoryUsageDaily, error) {
	day := UTCDaySQL(q)
	var rows []struct {
		RepositoryUsageDaily
		UTCDay string
	}
	text := day // SQLite's is text
	if q.Dialector.Name() == "postgres" {
		text = "TO_CHAR(" + day + ", 'YYYY-MM-DD')"
	}
	if err := q.Model(&LLMChatRecord{}).Where(repositoryCallSQL).
		Select(text + " AS utc_day, " + repositoryUsageSQL).Group("1, 2, 3").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]RepositoryUsageDaily, len(rows))
	for i, r := range rows {
		at, err := time.Parse(time.DateOnly, r.UTCDay)
		if err != nil {
			return nil, err
		}
		out[i] = r.RepositoryUsageDaily
		out[i].Day = at
	}
	return out, nil
}

// AddRepositoryUsage adds sums of chat records to repository_usage_daily. Call it
// in the transaction that seals their day or deletes them, after a write
// (HoldVCSRepositories), one at a time for a day.
func AddRepositoryUsage(tx *gorm.DB, rows []RepositoryUsageDaily) error {
	ids := make([]uint, len(rows))
	for i, r := range rows {
		ids[i] = r.RepositoryID
	}
	slices.Sort(ids)
	held, err := HoldVCSRepositories(tx, slices.Compact(ids))
	if err != nil {
		return err
	}
	slices.SortFunc(rows, func(a, b RepositoryUsageDaily) int {
		return cmp.Or(a.Day.Compare(b.Day), cmp.Compare(b.Cost, a.Cost), cmp.Compare(a.RepositoryID, b.RepositoryID), cmp.Compare(a.Currency, b.Currency))
	})
	type key struct {
		day        time.Time
		repository uint
		currency   string
	}
	sums := map[key]*RepositoryUsageDaily{}
	var add []*RepositoryUsageDaily
	kept := map[uint]bool{}
	for i := range rows {
		r := rows[i]
		if i == 0 || !r.Day.Equal(rows[i-1].Day) {
			var stored []uint
			if err := tx.Model(&RepositoryUsageDaily{}).Distinct("repository_id").Where("day = ? AND repository_id <> ?", r.Day, OtherRepositories).
				Pluck("repository_id", &stored).Error; err != nil {
				return err
			}
			clear(kept)
			for _, id := range stored {
				kept[id] = true
			}
		}
		if !held[r.RepositoryID] {
			r.RepositoryID = OtherRepositories
		} else if !kept[r.RepositoryID] {
			if len(kept) < MaxDailyRepositories {
				kept[r.RepositoryID] = true
			} else {
				r.RepositoryID = OtherRepositories
			}
		}
		k := key{r.Day, r.RepositoryID, r.Currency}
		if have := sums[k]; have != nil {
			have.add(&r)
			continue
		}
		sums[k] = &r
		add = append(add, &r)
	}
	if len(add) == 0 {
		return nil
	}
	var set clause.Set
	for _, column := range []string{"requests", "prompt_tokens", "response_tokens", "total_tokens", "cache_write_prompt_tokens",
		"cache_write_1h_prompt_tokens", "cache_read_prompt_tokens", "cost"} {
		set = append(set, clause.Assignment{Column: clause.Column{Name: column}, Value: gorm.Expr("repository_usage_daily." + column + " + excluded." + column)})
	}
	return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "day"}, {Name: "repository_id"}, {Name: "currency"}}, DoUpdates: set}).
		CreateInBatches(add, 500).Error
}

// RepositoryUsage is the usage of a repository in one currency. Its URL is
// empty for OtherRepositories, and only for them.
type RepositoryUsage struct {
	RepositoryUsageDaily
	URL string
}

// RepositoryUsages returns the usage per repository and currency in [from, to),
// most expensive first, at most limit rows. Sealed days come from
// repository_usage_daily, whole, and the others from the chat records, as in
// ReadUsage. Calls without a repository are not in it.
func RepositoryUsages(db *gorm.DB, from, to time.Time, limit int) ([]RepositoryUsage, error) {
	sealedBefore, err := SealedBefore(db)
	if err != nil {
		return nil, err
	}
	since := from
	if since.Before(sealedBefore) {
		since = sealedBefore
	}
	records := db.Model(&LLMChatRecord{}).Where(repositoryCallSQL).Where(TimeRange(db, "llm_chat_records.time_stamp", since, to)).
		Select(repositoryUsageSQL).Group("1, 2")
	days := db.Model(&RepositoryUsageDaily{}).Where("day >= ? AND day < ? AND day < ?", from.UTC(), to.UTC(), sealedBefore).
		Select("repository_id, currency, requests, prompt_tokens, response_tokens, total_tokens, cache_write_prompt_tokens, cache_write_1h_prompt_tokens, cache_read_prompt_tokens, cost")
	out := []RepositoryUsage{}
	err = db.Table("(? UNION ALL ?) AS u", records, days).Joins("LEFT JOIN vcs_repositories v ON v.id = u.repository_id").
		Select(`COALESCE(v.id, 0) AS repository_id, u.currency, COALESCE(v.url, '') AS url, SUM(u.requests) AS requests, SUM(u.prompt_tokens) AS prompt_tokens,
			SUM(u.response_tokens) AS response_tokens, SUM(u.total_tokens) AS total_tokens, SUM(u.cache_write_prompt_tokens) AS cache_write_prompt_tokens,
			SUM(u.cache_write_1h_prompt_tokens) AS cache_write_1h_prompt_tokens, SUM(u.cache_read_prompt_tokens) AS cache_read_prompt_tokens, SUM(u.cost) AS cost`).
		Group("v.id, u.currency, v.url").Order("cost DESC, 1, u.currency").Limit(limit).Find(&out).Error
	return out, err
}

// RevisionUsage is what the calls for a repository, at one revision or at any,
// used in each currency, and which sessions made them. Each call counts once,
// whichever session made it, so sessions with the same calls add up to it.
type RevisionUsage struct {
	Usage []SessionUsage // WorkUnitID is not set
	// Sessions are the ids of the sessions, at most limit; MoreSessions says
	// that there are others.
	Sessions     []uint
	MoreSessions bool
	// Purged says that calls for the repository could be deleted, maybe at this
	// revision: only their sum per repository and day is left, or that of
	// OtherRepositories, which this one may be in.
	Purged bool
}

// UsageOfRevision returns the usage of a repository by its address, which has to
// be clean (vcsref.CleanURL). A nil revision is any; an empty one is the calls
// that named none.
func UsageOfRevision(db *gorm.DB, repository string, revision *string, limit int) (out RevisionUsage, err error) {
	var sums []uint
	if err := db.Model(&VCSRepository{}).Where("url = ?", repository).Pluck("id", &sums).Error; err != nil {
		return out, err
	}
	if len(sums) > 0 {
		if err := out.read(db, sums[0], revision, limit); err != nil {
			return out, err
		}
	}
	// Last: a call that is moved into a sum meanwhile is in the usage or shows here.
	var purged []uint
	err = db.Model(&RepositoryUsageDaily{}).Where("repository_id IN ?", append(sums, OtherRepositories)).Limit(1).Pluck("repository_id", &purged).Error
	out.Purged = len(purged) > 0
	return out, err
}

// read reads the usage and the sessions of the calls that are stored.
func (out *RevisionUsage) read(db *gorm.DB, repository uint, revision *string, limit int) error {
	where, args := "r.vcs_repository_id = ? AND "+sessionCallWhereSQL, []any{repository}
	if revision != nil {
		where, args = where+" AND COALESCE(r.vcs_revision, '') = ?", append(args, *revision)
	}
	if err := db.Raw("SELECT "+sessionUsageSQL+" FROM llm_chat_records r WHERE "+where+" GROUP BY 1 ORDER BY 1", args...).Scan(&out.Usage).Error; err != nil {
		return err
	}
	if err := db.Raw(`SELECT w.id FROM work_units w WHERE w.type = 'session' AND (w.app_id, w.user_id, w.external_key) IN (
			SELECT r.app_id, COALESCE(r.identity_user_id, 0), r.session_id FROM llm_chat_records r WHERE r.session_id <> '' AND `+where+`)
		ORDER BY w.id LIMIT ?`, append(args, limit+1)...).Scan(&out.Sessions).Error; err != nil {
		return err
	}
	if out.MoreSessions = len(out.Sessions) > limit; out.MoreSessions {
		out.Sessions = out.Sessions[:limit]
	}
	return nil
}
