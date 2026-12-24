package data_session

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/go-openapi/strfmt"
	"github.com/google/uuid"
	pgvectorDriver "github.com/pgvector/pgvector-go"
	pineconeSDK "github.com/pinecone-io/go-pinecone/pinecone"
	redis "github.com/redis/go-redis/v9"
	weaviateSDK "github.com/weaviate/weaviate-go-client/v5/weaviate"
	"github.com/weaviate/weaviate-go-client/v5/weaviate/graphql"
	weaviateModels "github.com/weaviate/weaviate/entities/models"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/switches"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/embeddings"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/schema"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/textsplitter"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/vectorstores"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/vectorstores/pgvector"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/vectorstores/pinecone"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/vectorstores/qdrant"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/vectorstores/redisvector"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/vectorstores/weaviate"
)

type VectorStoreVendor string

const (
	VECTOR_PINECONE = "pinecone"
	VECTOR_CHROMA   = "chroma"
	VECTOR_PGVECTOR = "pgvector"
	VECTOR_REDIS    = "redis"
	VECTOR_QDRANT   = "qdrant"
	VECTOR_WEAVIATE = "weaviate"
)

// AVAILABLE_VECTOR_STORES lists the vector stores this build can use. Chroma
// needs cgo (see chroma.go), so a CGO_ENABLED=0 build leaves it out.
var AVAILABLE_VECTOR_STORES = availableVectorStores()

func availableVectorStores() []VectorStoreVendor {
	var stores []VectorStoreVendor
	if ChromaSupported {
		stores = append(stores, VECTOR_CHROMA)
	}
	return append(stores,
		VECTOR_PGVECTOR,
		VECTOR_PINECONE,
		VECTOR_REDIS,
		VECTOR_QDRANT,
		VECTOR_WEAVIATE,
	)
}

type DataSession struct {
	Sources map[uint]*models.Datasource
}

// NamespaceInfo represents a namespace/collection in a vector store
type NamespaceInfo struct {
	Name          string
	DocumentCount int // -1 if not supported by vector store
}

func NewDataSession(sources map[uint]*models.Datasource) *DataSession {
	return &DataSession{
		Sources: sources,
	}
}

// Search queries every datasource in the session and returns the combined
// results. A datasource that fails (an unreachable store, a missing
// embedder, Chroma in a build without cgo) is logged and skipped so the
// others still answer; Search errors only when every datasource fails.
func (ds *DataSession) Search(query string, n int) ([]schema.Document, error) {
	var results = make([]schema.Document, 0)
	var errs []error
	for _, d := range ds.Sources {
		docs, err := ds.searchSource(d, query, n)
		if err != nil {
			slog.Warn("datasource search failed; skipping it", "datasource_id", d.ID, "datasource", d.Name, "type", d.DBSourceType, "err", err)
			errs = append(errs, fmt.Errorf("datasource %q: %w", d.Name, err))
			continue
		}
		results = append(results, docs...)
	}
	if len(errs) > 0 && len(errs) == len(ds.Sources) {
		return nil, errors.Join(errs...)
	}

	return results, nil
}

// searchSource runs a similarity search against one datasource.
func (ds *DataSession) searchSource(d *models.Datasource, query string, n int) ([]schema.Document, error) {
	embedder, err := ds.getEmbedder(d)
	if err != nil {
		return nil, err
	}
	defer switches.CloseClient(embedder)

	store, err := openStore(ds, d, embedder)
	if err != nil {
		return nil, err
	}
	defer closeStore(store)

	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()

	docs, err := store.SimilaritySearch(ctx, query, n)
	if err != nil {
		return nil, err
	}

	for i := range docs {
		// Convert ChromaDB MetadataValue types to actual Go values
		convertedMetadata := make(map[string]any)
		for k, v := range docs[i].Metadata {
			// Check if value is a ChromaDB v2.MetadataValue and extract the actual value
			if chromaVal, ok := chromaMetadataValue(v); ok {
				convertedMetadata[k] = chromaVal
			} else if pbVal, ok := v.(*structpb.Value); ok {
				// Handle protobuf Value (for Pinecone compatibility)
				convertedMetadata[k] = pbVal.AsInterface()
			} else {
				convertedMetadata[k] = v
			}
		}
		docs[i].Metadata = convertedMetadata

		enc, ok := docs[i].Metadata["encoding"]
		if ok {
			if enc == "base64" {
				// base64 decode content
				decodedContent, err := base64.StdEncoding.DecodeString(docs[i].PageContent)
				if err != nil {
					slog.Error("error decoding base64 content", "err", err)
					continue
				}
				docs[i].PageContent = string(decodedContent)
			}
		}
	}

	return docs, nil
}

// SearchByVector performs similarity search using a pre-computed embedding vector
// This allows querying with custom embeddings without re-embedding the query
func (ds *DataSession) SearchByVector(dsID uint, vector []float32, n int) ([]schema.Document, error) {
	d, ok := ds.Sources[dsID]
	if !ok {
		return nil, fmt.Errorf("datasource with id %d not found", dsID)
	}

	embedder, err := ds.getEmbedder(d)
	if err != nil {
		return nil, err
	}
	defer switches.CloseClient(embedder)

	store, err := openStore(ds, d, embedder)
	if err != nil {
		return nil, err
	}
	defer closeStore(store)

	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()

	// Use vendor-specific similarity search with pre-computed vector
	var docs []schema.Document
	switch d.DBSourceType {
	case VECTOR_PINECONE:
		docs, err = ds.searchPineconeByVector(ctx, d, vector, n)
	case VECTOR_QDRANT:
		docs, err = ds.searchQdrantByVector(ctx, d, vector, n)
	case VECTOR_PGVECTOR:
		docs, err = ds.searchPGVectorByVector(ctx, d, vector, n)
	case VECTOR_CHROMA:
		docs, err = ds.searchChromaByVector(ctx, store, d, vector, n)
	case VECTOR_REDIS:
		docs, err = ds.searchRedisByVector(ctx, d, vector, n)
	case VECTOR_WEAVIATE:
		docs, err = ds.searchWeaviateByVector(ctx, d, vector, n)
	default:
		return nil, fmt.Errorf("vector search not implemented for %s", d.DBSourceType)
	}

	if err != nil {
		return nil, err
	}

	// Decode base64 content if needed
	for i := range docs {
		enc, ok := docs[i].Metadata["encoding"]
		if ok && enc == "base64" {
			decodedContent, err := base64.StdEncoding.DecodeString(docs[i].PageContent)
			if err != nil {
				slog.Error("error decoding base64 content", "err", err)
				continue
			}
			docs[i].PageContent = string(decodedContent)
		}
	}

	return docs, nil
}

func (ds *DataSession) ProcessRAGForDatasource(withDSID uint, db *gorm.DB) error {
	splitter := textsplitter.NewRecursiveCharacter(
		textsplitter.WithSeparators([]string{"\n\n", "\n", " ", ""}),
		textsplitter.WithChunkSize(2048),
	)

	dataSource, ok := ds.Sources[withDSID]
	if !ok {
		return fmt.Errorf("datasource with id %d not found", withDSID)
	}

	files := dataSource.Files

	texts := make([]string, 0)
	metas := make([]map[string]any, 0)

	for i, _ := range files {
		f := files[i]
		meta := map[string]any{
			"filename": f.FileName,
			"encoding": "base64", // for some reason it base64 encodes the pagecontent
		}

		texts = append(texts, f.Content)
		metas = append(metas, meta)

		f.LastProcessedOn = time.Now()
		err := f.Update(db)
		if err != nil {
			return err
		}
	}

	// fmt.Println("processing RAG for datasource with id", withDSID)
	asDocs, err := textsplitter.CreateDocuments(
		splitter,
		texts,
		metas)

	if err != nil {
		return err
	}

	slog.Info("creating embedding for datasource", "datasource_id", withDSID)
	err = ds.StoreEmbedding(withDSID, asDocs)
	if err != nil {
		return err
	}

	return nil
}

func (ds *DataSession) CreateEmbedding(dsID uint, texts []string) ([][]float32, error) {
	if len(ds.Sources) > 0 {
		d, ok := ds.Sources[dsID]
		if !ok {
			return nil, fmt.Errorf("datasource with id %d not found", dsID)
		}

		embedder, err := ds.getEmbedder(d)
		if err != nil {
			return nil, err
		}
		defer switches.CloseClient(embedder)

		embedding, err := embedder.EmbedDocuments(context.Background(), texts)
		if err != nil {
			return nil, err
		}

		return embedding, nil
	}

	return nil, fmt.Errorf("no datasources found")
}

func (ds *DataSession) StoreEmbedding(dsID uint, docs []schema.Document) error {
	if len(ds.Sources) > 0 {
		d, ok := ds.Sources[dsID]
		if !ok {
			return fmt.Errorf("datasource with id %d not found", dsID)
		}

		embedder, err := ds.getEmbedder(d)
		if err != nil {
			return err
		}
		defer switches.CloseClient(embedder)

		store, err := openStore(ds, d, embedder)
		if err != nil {
			return err
		}
		defer closeStore(store)

		_, err = store.AddDocuments(context.Background(), docs, addDocumentsOptions(d)...)
		if err != nil {
			return fmt.Errorf("add documents failed: %v", err)
		}

		return nil
	}

	return fmt.Errorf("no datasources found")
}

// addDocumentsOptions are the options StoreEmbedding adds a datasource's
// documents with. pgvector takes no namespace on add (its AddDocuments
// refuses one with ErrUnsupportedOptions); its collection is already the
// datasource's DBName (getStore).
func addDocumentsOptions(d *models.Datasource) []vectorstores.Option {
	if d.DBSourceType == VECTOR_PGVECTOR {
		return nil
	}
	return []vectorstores.Option{vectorstores.WithNameSpace(d.DBName)}
}

// getEmbedder builds the datasource's embedding client from its embedder,
// which callers load with the datasource (Preload("Embedder.LLM")). The caller
// closes it (switches.CloseClient).
func (ds *DataSession) getEmbedder(d *models.Datasource) (*embeddings.EmbedderImpl, error) {
	if d.Embedder == nil {
		return nil, fmt.Errorf("datasource %q has no embedder", d.Name)
	}
	spec, err := d.Embedder.Spec(true)
	if err != nil {
		return nil, fmt.Errorf("datasource %q: %w", d.Name, err)
	}
	return switches.GetEmbedder(spec)
}

// openStore is getStore; tests replace it.
var openStore = (*DataSession).getStore

// getStore builds the datasource's vector store. The caller closes it
// (closeStore).
func (ds *DataSession) getStore(d *models.Datasource, embedder *embeddings.EmbedderImpl) (vectorstores.VectorStore, error) {
	var store vectorstores.VectorStore
	var err error

	switch d.DBSourceType {
	case VECTOR_PINECONE:
		store, err = pinecone.New(
			pinecone.WithHost(d.DBConnString),
			pinecone.WithEmbedder(embedder),
			pinecone.WithAPIKey(d.DBConnAPIKey),
			pinecone.WithNameSpace(d.DBName),
			pinecone.WithHTTPClient(httpClient(d)),
			pinecone.WithGRPCDialOptions(grpcDialOptions(d)...))

	case VECTOR_PGVECTOR:
		store, err = pgvector.New(
			context.Background(),
			pgvector.WithConnectionURL(d.DBConnString),
			pgvector.WithEmbedder(embedder),
			pgvector.WithCollectionName(d.DBName),
			pgvectorDial(d),
		)

	case VECTOR_CHROMA:
		store, err = newChromaStore(d, embedder)

	case VECTOR_REDIS:
		store, err = redisvector.New(context.Background(),
			redisvector.WithConnectionURL(d.DBConnString),
			redisvector.WithEmbedder(embedder),
			redisvector.WithIndexName(d.DBName, false),
			redisvector.WithDialFn(rueidisDial(d)),
		)

	case VECTOR_QDRANT:
		url, err := url.Parse(d.DBConnString)
		if err != nil {
			return nil, err
		}

		store, err = qdrant.New(
			qdrant.WithAPIKey(d.DBConnAPIKey),
			qdrant.WithCollectionName(d.DBName),
			qdrant.WithEmbedder(embedder),
			qdrant.WithURL(*url),
			qdrant.WithHTTPClient(httpClient(d)),
		)

	case VECTOR_WEAVIATE:
		url, err := url.Parse(d.DBConnString)
		if err != nil {
			return nil, err
		}

		split := strings.Split(d.DBName, ":")
		if len(split) != 2 {
			return nil, fmt.Errorf("namespace must be in the form of indexName:namespace")
		}

		indexName := split[0]
		namespace := split[1]

		store, err = weaviate.New(
			weaviate.WithHost(url.Host),
			weaviate.WithAPIKey(d.DBConnAPIKey),
			weaviate.WithEmbedder(embedder),
			weaviate.WithNameSpace(namespace),
			weaviate.WithScheme(url.Scheme),
			weaviate.WithIndexName(indexName),
			weaviate.WithHTTPClient(httpClient(d)),
		)

	default:
		return nil, fmt.Errorf("unsupported store type")
	}

	if err != nil {
		return nil, err
	}

	return store, nil
}

// StoreDocumentsWithVectors stores documents with pre-computed embedding vectors
// This bypasses the embedder and uses vendor-specific APIs to store vectors directly
func (ds *DataSession) StoreDocumentsWithVectors(dsID uint, contents []string, vectors [][]float32, metadatas []map[string]any) error {
	if len(contents) != len(vectors) {
		return fmt.Errorf("contents and vectors length mismatch: %d vs %d", len(contents), len(vectors))
	}

	if len(ds.Sources) == 0 {
		return fmt.Errorf("no datasources found")
	}

	d, ok := ds.Sources[dsID]
	if !ok {
		return fmt.Errorf("datasource with id %d not found", dsID)
	}

	// Get embedder (needed for vector store initialization, even though we won't use it for embedding)
	embedder, err := ds.getEmbedder(d)
	if err != nil {
		return err
	}
	defer switches.CloseClient(embedder)

	// Get the vector store
	store, err := openStore(ds, d, embedder)
	if err != nil {
		return err
	}
	defer closeStore(store)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Use vendor-specific logic to store pre-computed vectors
	switch d.DBSourceType {
	case VECTOR_PINECONE:
		return ds.storeToPinecone(ctx, store, d, contents, vectors, metadatas)
	case VECTOR_QDRANT:
		return ds.storeToQdrant(ctx, store, d, contents, vectors, metadatas)
	case VECTOR_PGVECTOR:
		return ds.storeToPGVector(ctx, store, d, contents, vectors, metadatas)
	case VECTOR_CHROMA:
		return ds.storeToChroma(ctx, store, d, contents, vectors, metadatas)
	case VECTOR_REDIS:
		return ds.storeToRedis(ctx, store, d, contents, vectors, metadatas)
	case VECTOR_WEAVIATE:
		return ds.storeToWeaviate(ctx, store, d, contents, vectors, metadatas)
	default:
		return fmt.Errorf("pre-computed vector storage not implemented for %s - please use ProcessAndStoreDocuments instead", d.DBSourceType)
	}
}

// Helper methods for vendor-specific vector storage
// These use the underlying vector store's direct upsert methods

func (ds *DataSession) storeToPinecone(ctx context.Context, store vectorstores.VectorStore, d *models.Datasource, contents []string, vectors [][]float32, metadatas []map[string]any) error {
	// Create Pinecone client directly
	pc, err := pineconeClient(d)
	if err != nil {
		return fmt.Errorf("failed to create pinecone client: %w", err)
	}

	// Parse host to get index name
	// Expected format: https://index-name-abc123.svc.pinecone.io
	parsedURL, err := url.Parse(d.DBConnString)
	if err != nil {
		return fmt.Errorf("failed to parse pinecone host: %w", err)
	}

	// Extract index name from subdomain
	hostParts := strings.Split(parsedURL.Host, ".")
	if len(hostParts) < 1 {
		return fmt.Errorf("invalid pinecone host format")
	}
	indexName := hostParts[0]

	// Get index connection
	idx, err := pc.Index(pineconeSDK.NewIndexConnParams{Host: d.DBConnString}, grpcDialOptions(d)...)
	if err != nil {
		return fmt.Errorf("failed to connect to pinecone index: %w", err)
	}
	defer idx.Close()

	// Prepare vectors for upsert
	pineconeVectors := make([]*pineconeSDK.Vector, len(contents))
	for i := range contents {
		vectorID := fmt.Sprintf("%s-%d-%s", indexName, i, uuid.New().String())

		// Convert metadata to map for JSON marshaling
		metadataMap := make(map[string]interface{})
		if len(metadatas) > i {
			for k, v := range metadatas[i] {
				metadataMap[k] = v
			}
		}
		metadataMap["content"] = contents[i] // Store content in metadata

		// Marshal to JSON and back to create structpb-compatible metadata
		metadataJSON, err := json.Marshal(metadataMap)
		if err != nil {
			return fmt.Errorf("failed to marshal metadata: %w", err)
		}

		var metadata pineconeSDK.Metadata
		err = json.Unmarshal(metadataJSON, &metadata)
		if err != nil {
			return fmt.Errorf("failed to unmarshal metadata: %w", err)
		}

		pineconeVectors[i] = &pineconeSDK.Vector{
			Id:       vectorID,
			Values:   vectors[i],
			Metadata: &metadata,
		}
	}

	// Upsert vectors
	namespace := d.DBName
	_, err = idx.UpsertVectors(ctx, pineconeVectors)
	if err != nil {
		return fmt.Errorf("failed to upsert vectors to pinecone (namespace: %s): %w", namespace, err)
	}

	slog.Info("Successfully stored vectors in Pinecone", "count", len(vectors), "namespace", namespace)
	return nil
}

func (ds *DataSession) storeToQdrant(ctx context.Context, store vectorstores.VectorStore, d *models.Datasource, contents []string, vectors [][]float32, metadatas []map[string]any) error {
	// Qdrant SDK not available in go.mod - would need to add github.com/qdrant/go-client
	slog.Warn("Qdrant SDK not available - add github.com/qdrant/go-client to go.mod to enable pre-computed storage")
	return fmt.Errorf("qdrant pre-computed storage requires SDK installation - use ProcessAndStoreDocuments")
}

func (ds *DataSession) storeToPGVector(ctx context.Context, store vectorstores.VectorStore, d *models.Datasource, contents []string, vectors [][]float32, metadatas []map[string]any) error {
	// Get the underlying database connection from the pgvector store
	// Since langchaingo doesn't expose it, we need to create our own connection
	db, closeDB, err := openPostgres(d)
	if err != nil {
		return fmt.Errorf("failed to connect to postgres: %w", err)
	}
	defer closeDB()

	// Table name is the collection name
	tableName := d.DBName

	// Insert vectors directly using SQL
	for i := range contents {
		vectorID := uuid.New().String()

		// Convert metadata to JSON
		metadataJSON, err := json.Marshal(metadatas[i])
		if err != nil {
			return fmt.Errorf("failed to marshal metadata: %w", err)
		}

		// Create pgvector.Vector from float32 slice
		pgVector := pgvectorDriver.NewVector(vectors[i])

		// Insert into the table
		// Assuming table structure: id, content, embedding, metadata
		query := fmt.Sprintf(`
			INSERT INTO %s (id, content, embedding, metadata)
			VALUES (?, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET
				content = EXCLUDED.content,
				embedding = EXCLUDED.embedding,
				metadata = EXCLUDED.metadata
		`, tableName)

		err = db.Exec(query, vectorID, contents[i], pgVector, string(metadataJSON)).Error
		if err != nil {
			return fmt.Errorf("failed to insert vector into pgvector: %w", err)
		}
	}

	slog.Info("Successfully stored vectors in PGVector", "count", len(vectors), "table", tableName)
	return nil
}

func (ds *DataSession) storeToRedis(ctx context.Context, store vectorstores.VectorStore, d *models.Datasource, contents []string, vectors [][]float32, metadatas []map[string]any) error {
	// Create Redis client
	opt, err := redis.ParseURL(d.DBConnString)
	if err != nil {
		return fmt.Errorf("failed to parse redis URL: %w", err)
	}
	redisDialer(d, opt)

	client := redis.NewClient(opt)
	defer client.Close()

	// Ping to verify connection
	if err := client.Ping(ctx).Err(); err != nil {
		return fmt.Errorf("failed to connect to redis: %w", err)
	}

	// Store vectors using hash structure
	// Key format: {indexName}:vector:{id}
	indexName := d.DBName

	for i := range contents {
		vectorID := uuid.New().String()
		key := fmt.Sprintf("%s:vector:%s", indexName, vectorID)

		// Serialize vector as JSON
		vectorJSON, err := json.Marshal(vectors[i])
		if err != nil {
			return fmt.Errorf("failed to marshal vector: %w", err)
		}

		// Serialize metadata
		metadataJSON, err := json.Marshal(metadatas[i])
		if err != nil {
			return fmt.Errorf("failed to marshal metadata: %w", err)
		}

		// Store as Redis hash
		err = client.HSet(ctx, key, map[string]interface{}{
			"id":       vectorID,
			"content":  contents[i],
			"vector":   string(vectorJSON),
			"metadata": string(metadataJSON),
		}).Err()

		if err != nil {
			return fmt.Errorf("failed to store vector in redis: %w", err)
		}
	}

	slog.Info("Successfully stored vectors in Redis", "count", len(vectors), "index", indexName)
	return nil
}

func (ds *DataSession) storeToWeaviate(ctx context.Context, store vectorstores.VectorStore, d *models.Datasource, contents []string, vectors [][]float32, metadatas []map[string]any) error {
	// Parse namespace format: IndexName:Namespace
	split := strings.Split(d.DBName, ":")
	if len(split) != 2 {
		return fmt.Errorf("invalid weaviate namespace format, expected IndexName:Namespace, got: %s", d.DBName)
	}
	className := split[0]

	// Parse connection URL
	parsedURL, err := url.Parse(d.DBConnString)
	if err != nil {
		return fmt.Errorf("failed to parse weaviate URL: %w", err)
	}

	// Create Weaviate client
	cfg := weaviateConfig(d, parsedURL)

	client, err := weaviateSDK.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("failed to create weaviate client: %w", err)
	}

	// Prepare batch objects
	objects := make([]*weaviateModels.Object, len(contents))
	for i := range contents {
		vectorID := uuid.New().String()

		// Prepare properties
		properties := make(map[string]interface{})
		properties["content"] = contents[i]

		// Add metadata to properties
		if len(metadatas) > i {
			for k, v := range metadatas[i] {
				properties[k] = v
			}
		}

		objects[i] = &weaviateModels.Object{
			Class:      className,
			ID:         strfmt.UUID(vectorID),
			Vector:     vectors[i],
			Properties: properties,
		}
	}

	// Batch create objects
	results, err := client.Batch().ObjectsBatcher().
		WithObjects(objects...).
		Do(ctx)

	if err != nil {
		return fmt.Errorf("failed to batch create weaviate objects: %w", err)
	}

	// Check for errors in results
	if results != nil {
		for i, result := range results {
			if result.Result != nil && result.Result.Errors != nil && result.Result.Errors.Error != nil {
				slog.Warn("Error storing object in Weaviate", "index", i, "error", result.Result.Errors.Error[0].Message)
			}
		}
	}

	slog.Info("Successfully stored vectors in Weaviate", "count", len(vectors), "class", className)
	return nil
}

// === Vector Search Helper Methods ===

func (ds *DataSession) searchPineconeByVector(ctx context.Context, d *models.Datasource, vector []float32, topK int) ([]schema.Document, error) {
	// Create Pinecone client
	pc, err := pineconeClient(d)
	if err != nil {
		return nil, fmt.Errorf("failed to create pinecone client: %w", err)
	}

	// Get index connection
	idx, err := pc.Index(pineconeSDK.NewIndexConnParams{Host: d.DBConnString}, grpcDialOptions(d)...)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to pinecone index: %w", err)
	}
	defer idx.Close()

	// Query with vector
	queryResp, err := idx.QueryByVectorValues(ctx, &pineconeSDK.QueryByVectorValuesRequest{
		Vector:          vector,
		TopK:            uint32(topK),
		IncludeMetadata: true,
		IncludeValues:   false,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to query pinecone: %w", err)
	}

	// Convert results to schema.Document
	docs := make([]schema.Document, 0, len(queryResp.Matches))
	for _, match := range queryResp.Matches {
		metadata := make(map[string]any)
		content := ""

		if match.Vector != nil && match.Vector.Metadata != nil {
			for k, v := range match.Vector.Metadata.Fields {
				// Extract actual value from protobuf Value type
				if k == "content" {
					// Content goes into PageContent, not metadata
					if strVal, ok := v.GetKind().(*structpb.Value_StringValue); ok {
						content = strVal.StringValue
					}
				} else {
					// Convert protobuf Value to actual Go value
					metadata[k] = v.AsInterface()
				}
			}
		}

		docs = append(docs, schema.Document{
			PageContent: content,
			Metadata:    metadata,
			Score:       match.Score,
		})
	}

	return docs, nil
}

func (ds *DataSession) searchQdrantByVector(ctx context.Context, d *models.Datasource, vector []float32, topK int) ([]schema.Document, error) {
	// Qdrant SDK not available
	return nil, fmt.Errorf("qdrant vector search requires SDK installation")
}

func (ds *DataSession) searchPGVectorByVector(ctx context.Context, d *models.Datasource, vector []float32, topK int) ([]schema.Document, error) {
	// Connect to PostgreSQL
	db, closeDB, err := openPostgres(d)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to postgres: %w", err)
	}
	defer closeDB()

	tableName := d.DBName
	pgVector := pgvectorDriver.NewVector(vector)

	// Query with vector similarity
	type Result struct {
		ID       string
		Content  string
		Metadata string
		Distance float32
	}

	var results []Result
	query := fmt.Sprintf(`
		SELECT id, content, metadata, 1 - (embedding <=> ?) as distance
		FROM %s
		ORDER BY embedding <=> ?
		LIMIT ?
	`, tableName)

	err = db.Raw(query, pgVector, pgVector, topK).Scan(&results).Error
	if err != nil {
		return nil, fmt.Errorf("failed to query pgvector: %w", err)
	}

	// Convert to schema.Document
	docs := make([]schema.Document, 0, len(results))
	for _, r := range results {
		metadata := make(map[string]any)
		if r.Metadata != "" {
			json.Unmarshal([]byte(r.Metadata), &metadata)
		}

		docs = append(docs, schema.Document{
			PageContent: r.Content,
			Metadata:    metadata,
			Score:       r.Distance,
		})
	}

	return docs, nil
}

func (ds *DataSession) searchRedisByVector(ctx context.Context, d *models.Datasource, vector []float32, topK int) ([]schema.Document, error) {
	// Redis vector search would require RediSearch module and specific index setup
	// This is a simplified implementation
	return nil, fmt.Errorf("redis vector search requires RediSearch module configuration")
}

func (ds *DataSession) searchWeaviateByVector(ctx context.Context, d *models.Datasource, vector []float32, topK int) ([]schema.Document, error) {
	// Parse namespace
	split := strings.Split(d.DBName, ":")
	if len(split) != 2 {
		return nil, fmt.Errorf("invalid weaviate namespace format")
	}
	className := split[0]

	// Parse URL
	parsedURL, err := url.Parse(d.DBConnString)
	if err != nil {
		return nil, fmt.Errorf("failed to parse weaviate URL: %w", err)
	}

	// Create client
	cfg := weaviateConfig(d, parsedURL)

	client, err := weaviateSDK.NewClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create weaviate client: %w", err)
	}

	// Build nearVector query
	nearVector := client.GraphQL().NearVectorArgBuilder().
		WithVector(vector)

	// Query
	fields := []graphql.Field{
		{Name: "content"},
	}

	result, err := client.GraphQL().Get().
		WithClassName(className).
		WithNearVector(nearVector).
		WithLimit(topK).
		WithFields(fields...).
		Do(ctx)

	if err != nil {
		return nil, fmt.Errorf("failed to query weaviate: %w", err)
	}

	// Parse results
	docs := make([]schema.Document, 0)
	if result != nil && result.Data != nil {
		// Extract data from GraphQL response
		if getMap, ok := result.Data["Get"].(map[string]interface{}); ok {
			if classResults, ok := getMap[className].([]interface{}); ok {
				for _, item := range classResults {
					if itemMap, ok := item.(map[string]interface{}); ok {
						content := ""
						if contentVal, ok := itemMap["content"]; ok {
							if contentStr, ok := contentVal.(string); ok {
								content = contentStr
							}
						}

						docs = append(docs, schema.Document{
							PageContent: content,
							Metadata:    itemMap,
							Score:       0, // Weaviate doesn't return scores directly in this query
						})
					}
				}
			}
		}
	}

	return docs, nil
}
