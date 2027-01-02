package models

import "time"

// Which repository coding agents worked on (TAS-114, both editions). No path,
// diff, message or pull request is stored. Revisions are opaque text.

// VCSRepository is a repository, by its URL without credentials, query or
// fragment.
type VCSRepository struct {
	ID uint `json:"id" gorm:"primaryKey"`
	// Type is the one the address was first reported with. Nothing reads it: one
	// address can be worked on with git and with jj, so the type is that of a
	// session (WorkUnitRepository.Type). It stays because builds from before
	// schema 112 write it.
	Type      string    `json:"type" gorm:"size:16;not null"`
	URL       string    `json:"url" gorm:"size:512;not null;uniqueIndex"`
	CreatedAt time.Time `json:"created_at"`
}

// TableName pins the table name.
func (VCSRepository) TableName() string { return "vcs_repositories" }

// WorkUnitRepository is a repository a session (WorkUnit) had calls for, with
// the revisions of its first and last one. A session can have several. Calls
// that name no revision count only while none does: a revision stays known, and
// its time is that of the call that named it.
type WorkUnitRepository struct {
	WorkUnitID    uint      `json:"work_unit_id" gorm:"primaryKey;autoIncrement:false"`
	RepositoryID  uint      `json:"repository_id" gorm:"primaryKey;autoIncrement:false;index"`
	FirstRevision string    `json:"first_revision" gorm:"size:255;not null;default:''"`
	FirstSeenAt   time.Time `json:"first_seen_at" gorm:"not null"`
	LastRevision  string    `json:"last_revision" gorm:"size:255;not null;default:''"`
	LastSeenAt    time.Time `json:"last_seen_at" gorm:"not null"`
	// Type is git, jj, hg or svn: that of the latest call that named one, at
	// TypeSeenAt. It is unknown when none did, and empty when no call since schema
	// 112 was stored.
	Type       string     `json:"type" gorm:"size:16;not null;default:''"`
	TypeSeenAt *time.Time `json:"type_seen_at,omitempty"`
}

// TableName pins the table name.
func (WorkUnitRepository) TableName() string { return "work_unit_repositories" }

// VCSReport is the working copy tyk-ai reported for a session, which can come
// before the session's first call. It is for the session's calls that say none
// themselves. A session has the latest one, until ExpiresAt.
type VCSReport struct {
	ID         uint      `json:"id" gorm:"primaryKey"`
	AppID      uint      `json:"app_id" gorm:"not null;uniqueIndex:idx_vcs_reports_session,priority:1"`
	UserID     uint      `json:"user_id" gorm:"not null;uniqueIndex:idx_vcs_reports_session,priority:2"`
	SessionID  string    `json:"session_id" gorm:"size:255;not null;uniqueIndex:idx_vcs_reports_session,priority:3"`
	Type       string    `json:"type" gorm:"size:16;not null"`
	Repository string    `json:"repository" gorm:"size:512;not null;default:''"` // as VCSRepository.URL
	Revision   string    `json:"revision" gorm:"size:255;not null;default:''"`
	ReceivedAt time.Time `json:"received_at" gorm:"not null"`
	ExpiresAt  time.Time `json:"expires_at" gorm:"not null;index"`
}

// TableName pins the table name.
func (VCSReport) TableName() string { return "vcs_reports" }

// RepositoryUsageDaily sums the chat records of a repository on one UTC day.
// It outlives them. Its columns have the names and units they have in
// UsageDaily.
type RepositoryUsageDaily struct {
	Day                      time.Time `json:"day" gorm:"primaryKey;type:date;index:idx_repository_usage_daily_repository_day,priority:2"`
	RepositoryID             uint      `json:"repository_id" gorm:"primaryKey;autoIncrement:false;index:idx_repository_usage_daily_repository_day,priority:1"`
	Currency                 string    `json:"currency" gorm:"primaryKey;size:8"`
	Requests                 int64     `json:"requests" gorm:"not null;default:0"`
	PromptTokens             int64     `json:"prompt_tokens" gorm:"not null;default:0"`
	ResponseTokens           int64     `json:"response_tokens" gorm:"not null;default:0"`
	TotalTokens              int64     `json:"total_tokens" gorm:"not null;default:0"`
	CacheWritePromptTokens   int64     `json:"cache_write_prompt_tokens" gorm:"not null;default:0"`
	CacheWrite1hPromptTokens int64     `json:"cache_write_1h_prompt_tokens" gorm:"column:cache_write_1h_prompt_tokens;not null;default:0"` // part of CacheWritePromptTokens
	CacheReadPromptTokens    int64     `json:"cache_read_prompt_tokens" gorm:"not null;default:0"`
	Cost                     float64   `json:"cost" gorm:"not null;default:0"`
}

// TableName pins the table name.
func (RepositoryUsageDaily) TableName() string { return "repository_usage_daily" }
