package services

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/models/wsstamp"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ErrVectorStoreUnavailable is returned when a datasource would use a vector
// store this build cannot reach: Chroma in a build without cgo.
var ErrVectorStoreUnavailable = errors.New("vector store not available in this build")

// vectorStoreAvailable reports whether this build can use dbSourceType.
// Chroma needs cgo (see data_session/chroma.go), and a CGO_ENABLED=0 build
// (an embedding host's) leaves it out of the vector store list.
func vectorStoreAvailable(dbSourceType string) error {
	if !chromaSupported && strings.EqualFold(dbSourceType, "chroma") {
		return fmt.Errorf("%w: chroma needs a build with cgo; choose another vector store", ErrVectorStoreUnavailable)
	}
	return nil
}

// UnavailableVectorStoreDatasources returns the datasources whose vector
// store this build cannot use (Chroma without cgo). Startup logs them: they
// fail every search and ingestion until moved to another store.
func (s *Service) UnavailableVectorStoreDatasources() ([]models.Datasource, error) {
	if chromaSupported {
		return nil, nil
	}
	var sources []models.Datasource
	err := s.DB.Select("id", "name", "db_source_type").Where("LOWER(db_source_type) = ?", "chroma").Order("id").Find(&sources).Error
	return sources, err
}

// CreateDatasource creates a new datasource using the default DB connection.
func (s *Service) CreateDatasource(name, shortDesc, longDesc, icon, url string, privacyScore int, userID uint, tagNames []string, dbConnString, dbSourceType, dbConnAPIKey, dbName string, embed EmbedderInput, active bool, namespace ...string) (*models.Datasource, error) {
	ns := ""
	if len(namespace) > 0 {
		ns = namespace[0]
	}
	return s.CreateDatasourceWithDB(s.DB, name, shortDesc, longDesc, icon, url, privacyScore, userID, tagNames, dbConnString, dbSourceType, dbConnAPIKey, dbName, embed, active, ns)
}

// CreateDatasourceWithDB creates a new datasource using the provided DB connection (supports transactions).
func (s *Service) CreateDatasourceWithDB(db *gorm.DB, name, shortDesc, longDesc, icon, url string, privacyScore int, userID uint, tagNames []string, dbConnString, dbSourceType, dbConnAPIKey, dbName string, embed EmbedderInput, active bool, namespace ...string) (*models.Datasource, error) {
	return s.CreateDatasourceWithRef(db, models.ExternalRef{}, nil, name, shortDesc, longDesc, icon, url, privacyScore, userID, tagNames,
		dbConnString, dbSourceType, dbConnAPIKey, dbName, embed, active, namespace...)
}

// CreateDatasourceWithRef is CreateDatasourceWithDB for a datasource with a
// caller-defined external_id and managed_by (TAS-49) and identity
// requirements (TAS-123; nil is none), stored with the row so the created
// event carries them and a failed create leaves nothing.
func (s *Service) CreateDatasourceWithRef(db *gorm.DB, ref models.ExternalRef, reqs *models.IdentityRequirements, name, shortDesc, longDesc, icon, url string, privacyScore int, userID uint, tagNames []string, dbConnString, dbSourceType, dbConnAPIKey, dbName string, embed EmbedderInput, active bool, namespace ...string) (*models.Datasource, error) {
	if err := vectorStoreAvailable(dbSourceType); err != nil {
		return nil, err
	}
	if err := validDatasourceRequirements(reqs); err != nil {
		return nil, err
	}
	datasource := &models.Datasource{
		ExternalRef:      ref,
		Name:             name,
		ShortDescription: shortDesc,
		LongDescription:  longDesc,
		Icon:             icon,
		Url:              url,
		PrivacyScore:     privacyScore,
		UserID:           userID,
		DBConnString:     dbConnString,
		DBSourceType:     dbSourceType,
		DBConnAPIKey:     dbConnAPIKey,
		DBName:           dbName,
		Active:           active,
	}
	if len(namespace) > 0 {
		datasource.Namespace = namespace[0]
	}
	setDatasourceRequirements(datasource, reqs)

	// The embedder is resolved on the caller's connection (it may be a
	// transaction) so an embedder created for this datasource commits or
	// rolls back with it.
	embed.VectorConn, embed.VectorAPIKey, embed.Namespace = dbConnString, dbConnAPIKey, datasource.Namespace
	embedder, err := s.resolveDatasourceEmbedder(db, nil, embed, name, privacyScore, userID)
	if err != nil {
		return nil, err
	}
	datasource.SetEmbedder(embedder)

	// Execute "before_create" hooks
	if s.HookManager != nil {
		hookResult, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeDatasource,
			HookBeforeCreate,
			datasource,
			uint32(userID),
		)
		if err != nil {
			return nil, fmt.Errorf("hook execution failed: %w", err)
		}

		// Check if operation was rejected
		if !hookResult.Allowed {
			return nil, fmt.Errorf("operation rejected by plugin: %s", hookResult.RejectionReason)
		}

		// Use modified object if hooks modified it
		if hookResult.ModifiedObject != nil {
			if modified, ok := hookResult.ModifiedObject.(*models.Datasource); ok {
				if err := s.applyHookEmbedEdits(db, datasource.Embedder, modified, userID); err != nil {
					return nil, err
				}
				datasource = modified
			}
		}

		// Merge plugin metadata
		if err := s.HookManager.MergeMetadata(datasource, hookResult.Metadata); err != nil {
			logger.Warn(fmt.Sprintf("Failed to merge hook metadata: %v", err))
		}
	}

	setDatasourceRequirements(datasource, reqs) // a hook's object too
	if err := datasource.Create(db); err != nil {
		return nil, err
	}

	if err := datasource.AddTags(db, tagNames); err != nil {
		return nil, err
	}

	// Auto-assign to Default data catalogue if not in any catalogue (Community
	// Edition only; Enterprise leaves catalogue membership to the admin).
	//
	// Runs on `db` for the same reason the tool path does: callers pass a
	// transaction (submission approval), and using s.DB here takes a second
	// connection whose write blocks on the caller's uncommitted row, deadlocking
	// the request. The error is returned rather than logged so a failure inside
	// a transaction surfaces as itself instead of poisoning the transaction.
	if err := s.ensureDatasourceInDefaultCatalogueTx(db, datasource); err != nil {
		return nil, err
	}

	// Execute "after_create" hooks
	if s.HookManager != nil {
		_, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeDatasource,
			HookAfterCreate,
			datasource,
			uint32(userID),
		)
		if err != nil {
			// Log but don't fail the operation
			logger.Warn(fmt.Sprintf("After-create hooks failed: %v", err))
		}
	}

	// Emit system event
	if s.SystemEvents != nil {
		s.SystemEvents.EmitDatasourceCreated(datasource, datasource.ID, userID)
	}

	return datasource, nil
}

func (s *Service) UpdateDatasource(id uint, name, shortDesc, longDesc, icon, url string, privacyScore int, dbConnString, dbSourceType, dbConnAPIKey, dbName string, embed EmbedderInput, active bool, tagNames []string, userID uint, namespace ...string) (*models.Datasource, error) {
	return s.UpdateDatasourceWithRef(models.ExternalRef{}, nil, id, name, shortDesc, longDesc, icon, url, privacyScore,
		dbConnString, dbSourceType, dbConnAPIKey, dbName, embed, active, tagNames, userID, namespace...)
}

// UpdateDatasourceWithRef is UpdateDatasource that also sets the
// datasource's external_id (adoption, while it has none), managed_by and
// identity requirements (TAS-123) in the same save, so a failed update
// leaves them as stored; empty values (nil requirements) leave the stored
// ones.
func (s *Service) UpdateDatasourceWithRef(ref models.ExternalRef, reqs *models.IdentityRequirements, id uint, name, shortDesc, longDesc, icon, url string, privacyScore int, dbConnString, dbSourceType, dbConnAPIKey, dbName string, embed EmbedderInput, active bool, tagNames []string, userID uint, namespace ...string) (*models.Datasource, error) {
	if err := validDatasourceRequirements(reqs); err != nil {
		return nil, err
	}
	datasource, err := s.GetDatasourceByID(id)
	if err != nil {
		return nil, err
	}
	if ref.ExternalID != "" {
		datasource.ExternalID = ref.ExternalID
	}
	if reqs == nil { // keep the stored ones, whatever a hook returns
		stored := datasource.IdentityRequirements
		reqs = &stored
	}
	setDatasourceRequirements(datasource, reqs)
	if ref.ManagedBy != "" {
		datasource.ManagedBy = ref.ManagedBy
	}

	datasource.Name = name
	datasource.ShortDescription = shortDesc
	datasource.LongDescription = longDesc
	datasource.Icon = icon
	datasource.Url = url
	datasource.PrivacyScore = privacyScore

	// Smart connection string update - preserve if empty
	if dbConnString != "" {
		datasource.DBConnString = dbConnString
	}
	if dbSourceType != "" {
		// Moving a datasource to a store this build cannot use is refused;
		// one already on it can still be edited or moved off it.
		if !strings.EqualFold(dbSourceType, datasource.DBSourceType) {
			if err := vectorStoreAvailable(dbSourceType); err != nil {
				return nil, err
			}
		}
		datasource.DBSourceType = dbSourceType
	}

	// Smart DB connection API key update logic
	if dbConnAPIKey == "[redacted]" {
		// Don't update API key if it's the redacted placeholder
	} else {
		// Empty string clears the key, any other value updates it
		datasource.DBConnAPIKey = dbConnAPIKey
	}

	// The embedder: an explicit id, or the legacy inline fields merged onto
	// the current embedder (empty vendor/url/model keep it, "[redacted]"
	// keeps the key, "" clears it). A change never edits a shared embedder;
	// it moves this datasource to one that matches.
	// The namespace the datasource will have after this update.
	targetNS := datasource.Namespace
	if len(namespace) > 0 {
		targetNS = namespace[0]
	}
	embed.VectorConn, embed.VectorAPIKey, embed.Namespace = datasource.DBConnString, datasource.DBConnAPIKey, targetNS
	// An embedder created for the datasource here lands in the datasource's
	// Workspace (wsstamp.WithWorkspace), as one created with it does.
	embedDB := s.DB.WithContext(wsstamp.WithWorkspace(context.Background(), datasource.WorkspaceID))
	embedder, err := s.resolveDatasourceEmbedder(embedDB, datasource.Embedder, embed, name, privacyScore, userID)
	if err != nil {
		return nil, err
	}
	datasource.SetEmbedder(embedder)
	datasource.DBName = dbName
	datasource.Active = active
	datasource.UserID = userID
	if len(namespace) > 0 {
		datasource.Namespace = namespace[0]
	}

	oldTags := []string{}
	for _, tag := range datasource.Tags {
		oldTags = append(oldTags, tag.Name)
	}

	// Execute "before_update" hooks
	if s.HookManager != nil {
		hookResult, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeDatasource,
			HookBeforeUpdate,
			datasource,
			uint32(userID),
		)
		if err != nil {
			return nil, fmt.Errorf("hook execution failed: %w", err)
		}

		// Check if operation was rejected
		if !hookResult.Allowed {
			return nil, fmt.Errorf("operation rejected by plugin: %s", hookResult.RejectionReason)
		}

		// Use modified object if hooks modified it
		if hookResult.ModifiedObject != nil {
			if modified, ok := hookResult.ModifiedObject.(*models.Datasource); ok {
				if err := s.applyHookEmbedEdits(embedDB, datasource.Embedder, modified, userID); err != nil {
					return nil, err
				}
				datasource = modified
			}
		}

		// Merge plugin metadata
		if err := s.HookManager.MergeMetadata(datasource, hookResult.Metadata); err != nil {
			logger.Warn(fmt.Sprintf("Failed to merge hook metadata: %v", err))
		}
	}

	setDatasourceRequirements(datasource, reqs) // a hook's object too
	if err := datasource.Update(s.DB); err != nil {
		return nil, err
	}

	if err := datasource.RemoveTags(s.DB, oldTags); err != nil {
		return nil, err
	}

	if err := datasource.AddTags(s.DB, tagNames); err != nil {
		return nil, err
	}

	// Execute "after_update" hooks
	if s.HookManager != nil {
		_, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeDatasource,
			HookAfterUpdate,
			datasource,
			uint32(userID),
		)
		if err != nil {
			// Log but don't fail the operation
			logger.Warn(fmt.Sprintf("After-update hooks failed: %v", err))
		}
	}

	// Emit system event
	if s.SystemEvents != nil {
		s.SystemEvents.EmitDatasourceUpdated(datasource, datasource.ID, userID)
	}

	return datasource, nil
}

func (s *Service) GetDatasourceByID(id uint) (*models.Datasource, error) {
	datasource := models.NewDatasource()
	if err := datasource.Get(s.DB, id); err != nil {
		return nil, err
	}

	datasource.DBConnAPIKey = secrets.GetValue(datasource.DBConnAPIKey, true) // preserve reference for API responses
	return datasource, nil
}

// GetDatasourceByIDResolved returns a datasource with all secret references
// resolved to their actual values. Use this for internal operations (embedding,
// vector store access) where the actual API keys are needed. The embedder's
// references are resolved when its spec is taken (DatasourceEmbedderSpec).
func (s *Service) GetDatasourceByIDResolved(id uint) (*models.Datasource, error) {
	datasource := models.NewDatasource()
	if err := datasource.Get(s.DB, id); err != nil {
		return nil, err
	}

	datasource.DBConnAPIKey = secrets.GetValue(datasource.DBConnAPIKey, false) // resolve actual value for internal use
	return datasource, nil
}

func (s *Service) DeleteDatasource(id uint) error {
	return s.deleteDatasource(id, true)
}

// DeleteDatasourceWithoutEvent is DeleteDatasource without the
// system.datasource.deleted event, for a caller that emits it itself
// (DELETE /datasources/by-external-id/..., whose event carries the
// external_id).
func (s *Service) DeleteDatasourceWithoutEvent(id uint) error {
	return s.deleteDatasource(id, false)
}

func (s *Service) deleteDatasource(id uint, emit bool) error {
	datasource, err := s.GetDatasourceByID(id)
	if err != nil {
		return err
	}

	// Execute "before_delete" hooks
	if s.HookManager != nil {
		hookResult, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeDatasource,
			HookBeforeDelete,
			datasource,
			uint32(datasource.UserID),
		)
		if err != nil {
			return fmt.Errorf("hook execution failed: %w", err)
		}

		// Check if operation was rejected
		if !hookResult.Allowed {
			return fmt.Errorf("operation rejected by plugin: %s", hookResult.RejectionReason)
		}
	}

	if err := datasource.Delete(s.DB); err != nil {
		return err
	}

	// Execute "after_delete" hooks
	if s.HookManager != nil {
		_, err := s.HookManager.ExecuteHooks(
			context.Background(),
			ObjectTypeDatasource,
			HookAfterDelete,
			datasource,
			uint32(datasource.UserID),
		)
		if err != nil {
			// Log but don't fail the operation
			logger.Warn(fmt.Sprintf("After-delete hooks failed: %v", err))
		}
	}

	// Emit system event
	if emit && s.SystemEvents != nil {
		s.SystemEvents.EmitDatasourceDeleted(id, datasource.UserID)
	}

	return nil
}

// CloneDatasource creates a copy of an existing datasource with all configuration including API keys
func (s *Service) CloneDatasource(sourceDatasourceID uint) (*models.Datasource, error) {
	return s.CloneDatasourceWithDB(s.DB, sourceDatasourceID)
}

// CloneDatasourceWithDB is CloneDatasource creating the copy on db (a
// transaction, or a connection carrying the Workspace the copy lands in).
func (s *Service) CloneDatasourceWithDB(db *gorm.DB, sourceDatasourceID uint) (*models.Datasource, error) {
	// Get source datasource with all relationships
	source, err := s.GetDatasourceByID(sourceDatasourceID)
	if err != nil {
		return nil, fmt.Errorf("failed to get source datasource: %w", err)
	}

	// Extract tag names for re-association
	tagNames := make([]string, len(source.Tags))
	for i, tag := range source.Tags {
		tagNames[i] = tag.Name
	}

	// Create cloned datasource with "Copy of" prefix and inactive status.
	// It keeps the vector store key and shares the source's embedder.
	cloned, err := s.CreateDatasourceWithDB(db,
		fmt.Sprintf("Copy of %s", source.Name), // New name
		source.ShortDescription,
		source.LongDescription,
		source.Icon,
		source.Url,
		source.PrivacyScore,
		source.UserID,
		tagNames,
		source.DBConnString,
		source.DBSourceType,
		source.DBConnAPIKey, // API key preserved
		source.DBName,
		EmbedderInput{EmbedderID: embedderIDOrZero(source.EmbedderID)},
		false, // Start inactive for safety
	)

	if err != nil {
		return nil, fmt.Errorf("failed to create cloned datasource: %w", err)
	}

	logger.Info(fmt.Sprintf("Datasource cloned successfully: source_id=%d, cloned_id=%d, cloned_name=%s",
		sourceDatasourceID, cloned.ID, cloned.Name))

	return cloned, nil
}

func (s *Service) GetAllDatasources(pageSize int, pageNumber int, all bool, opts ...ListOptions) (models.Datasources, int64, int, error) {
	var datasources models.Datasources
	totalCount, totalPages, err := datasources.GetAll(s.DB, pageSize, pageNumber, all,
		firstListOptions(opts).Scopes("name", "short_description")...)
	if err != nil {
		return nil, 0, 0, err
	}
	return datasources, totalCount, totalPages, nil
}

// GetAllDatasourcesWithFilters returns all datasources with filtering by active status and user ID
func (s *Service) GetAllDatasourcesWithFilters(pageSize int, pageNumber int, all bool, isActive *bool, userID *uint) (models.Datasources, int64, int, error) {
	var datasources models.Datasources
	totalCount, totalPages, err := datasources.GetAllWithFilters(s.DB, pageSize, pageNumber, all, isActive, userID)
	if err != nil {
		return nil, 0, 0, err
	}
	return datasources, totalCount, totalPages, nil
}

func (s *Service) GetActiveDatasources() ([]models.Datasource, error) {
	var datasources models.Datasources
	if err := datasources.GetActiveDataSources(s.DB); err != nil {
		return nil, err
	}
	return []models.Datasource(datasources), nil
}

func (s *Service) SearchDatasources(query string, filters ...func(*gorm.DB) *gorm.DB) (models.Datasources, error) {
	var datasources models.Datasources
	if err := datasources.Search(s.DB.Scopes(filters...), query); err != nil {
		return nil, err
	}

	for i := range datasources {
		datasources[i].DBConnAPIKey = secrets.GetValue(datasources[i].DBConnAPIKey, true) // preserve reference for API responses
	}

	return datasources, nil
}

func (s *Service) GetDatasourcesByTag(tagName string, filters ...func(*gorm.DB) *gorm.DB) (models.Datasources, error) {
	var datasources models.Datasources
	if err := datasources.GetByTag(s.DB.Scopes(filters...), tagName); err != nil {
		return nil, err
	}
	return datasources, nil
}

func (s *Service) AddTagsToDatasource(datasourceID uint, tagNames []string) error {
	datasource, err := s.GetDatasourceByID(datasourceID)
	if err != nil {
		return err
	}

	return datasource.AddTags(s.DB, tagNames)
}

func (s *Service) GetDatasourcesByMinPrivacyScore(minScore int) (models.Datasources, error) {
	var datasources models.Datasources
	if err := datasources.GetByMinPrivacyScore(s.DB, minScore); err != nil {
		return nil, err
	}
	return datasources, nil
}

func (s *Service) GetDatasourcesByMaxPrivacyScore(maxScore int) (models.Datasources, error) {
	var datasources models.Datasources
	if err := datasources.GetByMaxPrivacyScore(s.DB, maxScore); err != nil {
		return nil, err
	}
	return datasources, nil
}

func (s *Service) GetDatasourcesByPrivacyScoreRange(minScore, maxScore int) (models.Datasources, error) {
	var datasources models.Datasources
	if err := datasources.GetByPrivacyScoreRange(s.DB, minScore, maxScore); err != nil {
		return nil, err
	}
	return datasources, nil
}

func (s *Service) GetDatasourcesByUserID(userID uint) (models.Datasources, error) {
	var datasources models.Datasources
	if err := datasources.GetByUserID(s.DB, userID); err != nil {
		return nil, err
	}
	return datasources, nil
}

// AddFileStoreToTool adds a FileStore to a Tool
func (s *Service) AddFileToDatasource(dsID uint, fileStoreID uint) error {
	ds, err := s.GetDatasourceByID(dsID)
	if err != nil {
		return err
	}

	fileStore := &models.FileStore{}
	if err := fileStore.Get(s.DB, fileStoreID); err != nil {
		return err
	}

	return ds.AddFileStore(s.DB, fileStore)
}

// RemoveFileStoreFromTool removes a FileStore from a Tool
func (s *Service) RemoveFileFromDatasource(dsID uint, fileStoreID uint) error {
	ds, err := s.GetDatasourceByID(dsID)
	if err != nil {
		return err
	}

	fileStore := &models.FileStore{}
	if err := fileStore.Get(s.DB, fileStoreID); err != nil {
		return err
	}

	return ds.RemoveFileStore(s.DB, fileStore)
}

// ensureDatasourceInDefaultCatalogueTx adds a datasource to the Default data
// catalogue when it is not in any catalogue yet, using the caller's connection.
//
// Takes db so it joins the caller's transaction. The previous version used
// s.DB unconditionally, which deadlocked every submission approval: its write
// waited on a row the caller's own open transaction had not committed.
//
// The membership count reads data_catalogue_data_sources directly. It used to
// ask Association("DataCatalogues"), and models.Datasource declares no such
// field -- the relation is only DataCatalogue.Datasources -- so the count came
// back 0 for a datasource already in a catalogue and the guard never fired.
//
// Community Edition only: in Enterprise builds catalogues are the access
// control, so the datasource stays out of every catalogue until an
// administrator grants it; see autoAddToDefaultCatalogue.
func (s *Service) ensureDatasourceInDefaultCatalogueTx(db *gorm.DB, datasource *models.Datasource) error {
	if !autoAddToDefaultCatalogue() {
		return nil
	}

	var count int64
	if err := db.Table("data_catalogue_data_sources").
		Where("datasource_id = ?", datasource.ID).Count(&count).Error; err != nil {
		return fmt.Errorf("failed to check datasource catalogue membership: %w", err)
	}
	if count > 0 {
		return nil
	}

	defaultCatalogue, err := models.GetOrCreateDefaultDataCatalogue(db)
	if err != nil {
		return fmt.Errorf("failed to get default data catalogue: %w", err)
	}

	if err := db.Model(defaultCatalogue).Association("Datasources").Append(datasource); err != nil {
		return fmt.Errorf("failed to add datasource to default catalogue: %w", err)
	}

	logger.Infof("Auto-assigned datasource '%s' (ID: %d) to Default data catalogue", datasource.Name, datasource.ID)
	return nil
}

// TODO:
// - StartProcessingFiles method (Starts RAG with DataSourceSession)
// - Make sure chats with default DS load them on init

// embedderIDOrZero turns a nullable embedder id into an explicit
// EmbedderInput id (0 = none).
func embedderIDOrZero(id *uint) *uint {
	v := uint(0)
	if id != nil {
		v = *id
	}
	return &v
}
