package trafficgen

import (
	"context"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// DefaultBatchSize is the rows per insert (and events per edge pulse).
// SQLite takes at most 32766 bound variables a statement, so 200 rows leaves
// a chat record room for 163 columns.
const DefaultBatchSize = 200

// IDs are the database IDs of a Dataset's fixtures.
type IDs struct {
	Team uint
	Apps map[string]uint
	LLMs map[string]uint
}

// EnsureFixtures creates the Dataset's sim Team, ModelPrices, LLMs and Apps
// where they do not exist (found by name; prices by model and vendor) and
// returns their IDs. A sim price that exists with other figures is an
// error: the scenario's costs would not match what pricing computes.
func EnsureFixtures(ctx context.Context, db *gorm.DB, ds *Dataset) (*IDs, error) {
	ids := &IDs{Apps: map[string]uint{}, LLMs: map[string]uint{}}
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var team models.Group
		if err := tx.Where(models.Group{Name: ds.Fixtures.Team}).FirstOrCreate(&team).Error; err != nil {
			return fmt.Errorf("team %s: %w", ds.Fixtures.Team, err)
		}
		ids.Team = team.ID
		for _, p := range ds.Fixtures.Prices {
			var mp models.ModelPrice
			want := models.ModelPrice{ModelName: p.Model, Vendor: p.Vendor, CPIT: p.CPIT, CPT: p.CPT, Currency: p.Currency}
			if err := tx.Where(models.ModelPrice{ModelName: p.Model, Vendor: p.Vendor}).Attrs(want).FirstOrCreate(&mp).Error; err != nil {
				return fmt.Errorf("price %s: %w", p.Model, err)
			}
			if mp.CPIT != p.CPIT || mp.CPT != p.CPT || mp.Currency != p.Currency {
				return fmt.Errorf("price %s/%s exists with other figures (cpit %g, cpt %g, %s); the scenario needs cpit %g, cpt %g, %s",
					p.Vendor, p.Model, mp.CPIT, mp.CPT, mp.Currency, p.CPIT, p.CPT, p.Currency)
			}
		}
		for _, l := range ds.Fixtures.LLMs {
			var llm models.LLM
			err := tx.Where("name = ?", l.Name).First(&llm).Error
			if err == gorm.ErrRecordNotFound {
				// Inactive: a sim LLM is never synced to edges or called.
				llm = models.LLM{Name: l.Name, Vendor: models.Vendor(l.Vendor), DefaultModel: l.Model, Active: false}
				err = llm.Create(tx)
			}
			if err != nil {
				return fmt.Errorf("LLM %s: %w", l.Name, err)
			}
			ids.LLMs[l.Name] = llm.ID
		}
		for _, name := range ds.Fixtures.Apps {
			var app models.App
			err := tx.Where("name = ?", name).First(&app).Error
			if err == gorm.ErrRecordNotFound {
				// Every App has a credential; a sim App's is never
				// activated, so it cannot call anything.
				cred, cerr := models.NewCredential()
				if cerr == nil {
					cerr = cred.Create(tx)
				}
				if cerr != nil {
					return fmt.Errorf("app %s credential: %w", name, cerr)
				}
				teamID := ids.Team
				app = models.App{Name: name, Description: "spend-traffic simulation", UserID: ds.owner,
					TeamID: &teamID, IsActive: true, CredentialID: cred.ID}
				err = tx.Create(&app).Error
			}
			if err != nil {
				return fmt.Errorf("app %s: %w", name, err)
			}
			ids.Apps[name] = app.ID
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// WriteDB creates the fixtures and inserts the Dataset's records as
// LLMChatRecord rows, batchSize at a time (DefaultBatchSize when 0). A
// Dataset is written once: if its Apps already have records it fails, as
// a second copy would double the spend (use another seed or a fresh
// database).
func WriteDB(ctx context.Context, db *gorm.DB, ds *Dataset, batchSize int) (*IDs, error) {
	if batchSize <= 0 {
		batchSize = DefaultBatchSize
	}
	ids, err := EnsureFixtures(ctx, db, ds)
	if err != nil {
		return nil, err
	}
	if err := RefuseRewrite(ctx, db, ids); err != nil {
		return nil, err
	}
	// One transaction: a failed batch leaves no records behind, so
	// RefuseRewrite does not block the retry.
	rows := ChatRecords(ds, ids)
	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for i := 0; i < len(rows); i += batchSize {
			end := min(i+batchSize, len(rows))
			if err := tx.Create(rows[i:end]).Error; err != nil {
				return fmt.Errorf("insert records %d-%d: %w", i, end, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// RefuseRewrite fails when the Dataset's Apps already have records: the
// scenario and seed were written before, through either path, and a second
// copy would double the spend.
func RefuseRewrite(ctx context.Context, db *gorm.DB, ids *IDs) error {
	appIDs := make([]uint, 0, len(ids.Apps))
	for _, id := range ids.Apps {
		appIDs = append(appIDs, id)
	}
	var n int64
	if err := db.WithContext(ctx).Model(&models.LLMChatRecord{}).Where("app_id IN ?", appIDs).Count(&n).Error; err != nil {
		return fmt.Errorf("count existing records: %w", err)
	}
	if n > 0 {
		return fmt.Errorf("the scenario's Apps already have %d records: this scenario and seed were written before; use another seed or a fresh database", n)
	}
	return nil
}

// ChatRecords are the Dataset's records as the rows WriteDB inserts. Every
// field, CreatedAt and UpdatedAt included, comes from the Dataset, so the
// same Dataset gives the same rows.
func ChatRecords(ds *Dataset, ids *IDs) []*models.LLMChatRecord {
	rows := make([]*models.LLMChatRecord, len(ds.Records))
	for i, r := range ds.Records {
		team := ids.Team
		rows[i] = &models.LLMChatRecord{
			Model:           gorm.Model{CreatedAt: r.Time, UpdatedAt: r.Time},
			Name:            r.Model,
			Vendor:          r.Vendor,
			LLMID:           ids.LLMs[r.LLM],
			AppID:           ids.Apps[r.App],
			UserID:          ds.owner,
			TeamID:          &team,
			TimeStamp:       r.Time,
			PromptTokens:    r.PromptTokens,
			ResponseTokens:  r.ResponseTokens,
			TotalTokens:     r.PromptTokens + r.ResponseTokens,
			Cost:            r.Cost,
			Currency:        r.Currency,
			InteractionType: models.ProxyInteraction,
			Choices:         1,
		}
	}
	return rows
}
