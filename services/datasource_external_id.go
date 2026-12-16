package services

import (
	"context"
	"sort"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/models/wsstamp"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// datasourceSpec is a datasource's operator-owned attributes: those of its
// create input, with the embedder as its connection (vendor, endpoint, key
// digest, model) rather than its id, so a spec that names the embedder a
// datasource already uses, by id or by its embed_* fields, compares equal
// and no embedder is looked up or created to decide a no-op. Server-owned
// fields are not in it: user_id (ownership), files, ingestion state,
// submission fields, the Workspace (fixed at create) and timestamps.
type datasourceSpec struct {
	Name                  string   `json:"name"`
	ShortDescription      string   `json:"short_description"`
	LongDescription       string   `json:"long_description"`
	Icon                  string   `json:"icon"`
	URL                   string   `json:"url"`
	PrivacyScore          int      `json:"privacy_score"`
	Tags                  []string `json:"tags"`
	DBConnStringDigest    string   `json:"db_conn_string_digest"`
	DBSourceType          string   `json:"db_source_type"`
	DBConnAPIKeyDigest    string   `json:"db_conn_api_key_digest"`
	DBName                string   `json:"db_name"`
	EmbedVendor           string   `json:"embed_vendor"`
	EmbedURL              string   `json:"embed_url"`
	EmbedAPIKeyDigest     string   `json:"embed_api_key_digest"`
	EmbedModel            string   `json:"embed_model"`
	Active                bool     `json:"active"`
	Namespace             string   `json:"namespace"`
	TracingContentModeMax string   `json:"tracing_content_mode_max"`
	AllowInternalHost     bool     `json:"allow_internal_host"`
	// IdentityRequirements is nil when there are none, so a datasource
	// without them keeps the view it had before they existed.
	IdentityRequirements *models.IdentityRequirements `json:"identity_requirements,omitempty"`
}

func datasourceSpecOf(d *models.Datasource) datasourceSpec {
	embed := d.EmbedFields(false)
	sp := datasourceSpec{
		Name: d.Name, ShortDescription: d.ShortDescription, LongDescription: d.LongDescription,
		Icon: d.Icon, URL: d.Url, PrivacyScore: d.PrivacyScore, Tags: []string{},
		DBConnStringDigest: digestOf(d.DBConnString), DBSourceType: d.DBSourceType,
		DBConnAPIKeyDigest: digestOf(d.DBConnAPIKey), DBName: d.DBName,
		EmbedVendor: embed.Vendor, EmbedURL: embed.URL, EmbedAPIKeyDigest: digestOf(embed.APIKey), EmbedModel: embed.Model,
		Active: d.Active, Namespace: d.Namespace,
		TracingContentModeMax: d.TracingContentModeMax, AllowInternalHost: d.AllowInternalHost,
	}
	if !d.IsZeroIdentityRequirements() {
		r := models.NormalizeIdentityRequirements(d.IdentityRequirements)
		sp.IdentityRequirements = &r
	}
	// A set: AddTags links a repeated name once, so ["x","x","y"] is
	// stored, and compares, as {x, y} (p8a.86).
	seen := map[string]bool{}
	for _, t := range d.Tags {
		if !seen[t.Name] {
			seen[t.Name] = true
			sp.Tags = append(sp.Tags, t.Name)
		}
	}
	sort.Strings(sp.Tags)
	return sp
}

// DatasourceEmbed is how a desired datasource names its embedder: by id
// (EmbedderID), or by its connection (the embed_* fields), resolved to an
// existing embedder or a new one only when the apply writes.
func datasourceEmbedInput(d *models.Datasource) EmbedderInput {
	if d.EmbedderID != nil {
		id := *d.EmbedderID
		return EmbedderInput{EmbedderID: &id}
	}
	if d.Embedder == nil {
		none := uint(0)
		return EmbedderInput{EmbedderID: &none} // no embedder
	}
	return EmbedderInput{Vendor: string(d.Embedder.Vendor), URL: d.Embedder.Endpoint, APIKey: d.Embedder.APIKey, Model: d.Embedder.ModelName}
}

func datasourceTags(d *models.Datasource) []string {
	tags := make([]string, 0, len(d.Tags))
	for _, t := range d.Tags {
		tags = append(tags, t.Name)
	}
	return tags
}

// DatasourceApplyAdapter wires datasources to Apply (PUT
// /datasources/by-external-id/...). Create and Update are the existing
// CreateDatasourceWithDB (as CreateDatasourceWithRef) and UpdateDatasource,
// so validation, hooks, embedder resolution, tags and the
// system.datasource.* events stay those of POST and PATCH. A no-op writes
// nothing, resolves no embedder and starts no ingestion.
//
// desired is built by the API: Embedder is a transient embedder carrying
// the embed_* fields (or EmbedderID the embedder_id), Tags the tag names,
// UserID the owner a create records, WorkspaceID where it lands.
func (s *Service) DatasourceApplyAdapter() ApplyAdapter[models.Datasource] {
	return ApplyAdapter[models.Datasource]{
		Kind: ExternalKindDatasource,
		Load: func(db *gorm.DB, id uint) (*models.Datasource, error) {
			d := models.NewDatasource()
			if err := d.Get(db, id); err != nil {
				return nil, err
			}
			return d, nil
		},
		Owned: func(d *models.Datasource) any { return datasourceSpecOf(d) },
		Create: func(db *gorm.DB, d *models.Datasource) (*models.Datasource, error) {
			parent := db.Statement.Context
			if parent == nil {
				parent = context.Background()
			}
			created, err := s.CreateDatasourceWithRef(s.DB.WithContext(wsstamp.WithWorkspace(parent, d.WorkspaceID)), d.ExternalRef,
				d.Name, d.ShortDescription, d.LongDescription, d.Icon, d.Url, d.PrivacyScore, d.UserID, datasourceTags(d),
				d.DBConnString, d.DBSourceType, d.DBConnAPIKey, d.DBName, datasourceEmbedInput(d), d.Active, d.Namespace)
			if err != nil {
				return nil, err
			}
			if d.TracingContentModeMax != "" {
				if err := s.SetDatasourceTracingContentModeMax(created.ID, d.TracingContentModeMax); err != nil {
					return nil, err
				}
			}
			if d.AllowInternalHost {
				if err := s.SetDatasourceAllowInternalHost(created.ID, true); err != nil {
					return nil, err
				}
			}
			if !d.IsZeroIdentityRequirements() {
				if err := s.SetDatasourceIdentityRequirements(created.ID, d.IdentityRequirements); err != nil {
					return nil, err
				}
			}
			return s.GetDatasourceByID(created.ID)
		},
		Update: func(_ *gorm.DB, stored, d *models.Datasource) (*models.Datasource, error) {
			// Written first, as PATCH does: UpdateDatasource reloads and saves
			// the row, so its event carries them.
			if d.TracingContentModeMax != stored.TracingContentModeMax {
				if err := s.SetDatasourceTracingContentModeMax(stored.ID, d.TracingContentModeMax); err != nil {
					return nil, err
				}
			}
			if d.AllowInternalHost != stored.AllowInternalHost {
				if err := s.SetDatasourceAllowInternalHost(stored.ID, d.AllowInternalHost); err != nil {
					return nil, err
				}
			}
			if models.NormalizeIdentityRequirements(d.IdentityRequirements) != stored.IdentityRequirements {
				if err := s.SetDatasourceIdentityRequirements(stored.ID, d.IdentityRequirements); err != nil {
					return nil, err
				}
			}
			// UpdateDatasource keeps a stored connection when given ""; an
			// apply's empty one clears it.
			clear := map[string]interface{}{}
			if d.DBConnString == "" && stored.DBConnString != "" {
				clear["db_conn_string"] = ""
			}
			if d.DBSourceType == "" && stored.DBSourceType != "" {
				clear["db_source_type"] = ""
			}
			if len(clear) > 0 {
				if err := s.DB.Model(&models.Datasource{ID: stored.ID}).Updates(clear).Error; err != nil {
					return nil, err
				}
			}
			if _, err := s.UpdateDatasourceWithRef(models.ExternalRef{ManagedBy: d.ManagedBy}, stored.ID, d.Name, d.ShortDescription, d.LongDescription, d.Icon, d.Url,
				d.PrivacyScore, d.DBConnString, d.DBSourceType, d.DBConnAPIKey, d.DBName, datasourceEmbedInput(d),
				d.Active, datasourceTags(d), stored.UserID, d.Namespace); err != nil {
				return nil, err
			}
			return s.GetDatasourceByID(stored.ID)
		},
	}
}
