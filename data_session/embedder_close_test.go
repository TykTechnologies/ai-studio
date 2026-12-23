package data_session

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/closingvendor"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/schema"
)

// Every call that builds an embedding client closes it, after its last use,
// whether the call works or fails.
func TestEmbeddersAreClosed(t *testing.T) {
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"result":[],"status":"ok"}`))
	}))
	defer store.Close()

	docs := []schema.Document{{PageContent: "a"}}
	for name, call := range map[string]func(*DataSession) error{
		"Search":          func(ds *DataSession) error { _, err := ds.Search("q", 1); return err },
		"SearchByVector":  func(ds *DataSession) error { _, err := ds.SearchByVector(1, []float32{1}, 1); return err },
		"CreateEmbedding": func(ds *DataSession) error { _, err := ds.CreateEmbedding(1, []string{"a"}); return err },
		"StoreEmbedding":  func(ds *DataSession) error { return ds.StoreEmbedding(1, docs) },
		"StoreDocumentsWithVectors": func(ds *DataSession) error {
			return ds.StoreDocumentsWithVectors(1, []string{"a"}, [][]float32{{1}}, nil)
		},
	} {
		for _, storeType := range []string{VECTOR_QDRANT, "no such store"} {
			t.Run(name+"/"+storeType, func(t *testing.T) {
				v := closingvendor.Register(t)
				ds := NewDataSession(map[uint]*models.Datasource{1: {
					Name: "d", DBSourceType: storeType, DBConnString: store.URL, DBName: "c", AllowInternalHost: true,
					Embedder: &models.Embedder{Vendor: closingvendor.Name, ModelName: "m"},
				}})
				err := call(ds)
				// Pre-computed vectors are not implemented for Qdrant.
				if storeType == VECTOR_QDRANT && name != "SearchByVector" && name != "StoreDocumentsWithVectors" {
					require.NoError(t, err)
				}
				assert.Equal(t, 1, v.Built())
				assert.Equal(t, 1, v.Closed())
				assert.Zero(t, v.Misused())
			})
		}
	}
}
