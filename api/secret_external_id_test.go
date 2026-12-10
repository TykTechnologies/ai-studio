package api

import (
	"bytes"
	"encoding/json"
	stdlog "log"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"

	"github.com/rs/zerolog"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// PUT, GET and DELETE /secrets/by-external-id/..., and external_id on POST,
// PATCH and the list (secret_external_id_handlers.go). The value is
// write-only: no response or log line carries it.

const secretByExt = "/api/v1/secrets/by-external-id/"

func secretBody(name, value string, extra map[string]interface{}) map[string]interface{} {
	attrs := map[string]interface{}{"var_name": name, "value": value}
	for k, v := range extra {
		attrs[k] = v
	}
	return map[string]interface{}{"data": map[string]interface{}{"type": "secrets", "attributes": attrs}}
}

func decodeSecret(t *testing.T, w *httptest.ResponseRecorder) SecretResponse {
	t.Helper()
	var doc struct{ Data SecretResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc), w.Body.String())
	return doc.Data
}

// captureLogs sends every logger Studio uses (zerolog, logrus, the standard
// library) and the process's stdout and stderr to one buffer until the
// returned function is called, which gives back what was written.
func captureLogs(t *testing.T) func() string {
	t.Helper()
	var buf bytes.Buffer
	var mu sync.Mutex
	w := writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return buf.Write(p) })
	prevZ, prevLevel := logger.Log.Logger(), zerolog.GlobalLevel()
	logger.Use(zerolog.New(w).Level(zerolog.TraceLevel))
	zerolog.SetGlobalLevel(zerolog.TraceLevel)
	prevLR, prevLRLevel := logrus.StandardLogger().Out, logrus.GetLevel()
	logrus.SetOutput(w)
	logrus.SetLevel(logrus.TraceLevel)
	prevStd := stdlog.Writer()
	stdlog.SetOutput(w)
	r, pw, err := os.Pipe()
	require.NoError(t, err)
	prevOut, prevErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = pw, pw
	done := make(chan struct{})
	go func() {
		chunk := make([]byte, 4096)
		for {
			n, err := r.Read(chunk)
			if n > 0 {
				_, _ = w.Write(chunk[:n])
			}
			if err != nil {
				close(done)
				return
			}
		}
	}()
	return func() string {
		os.Stdout, os.Stderr = prevOut, prevErr
		_ = pw.Close()
		<-done
		logger.Use(prevZ)
		zerolog.SetGlobalLevel(prevLevel)
		logrus.SetOutput(prevLR)
		logrus.SetLevel(prevLRLevel)
		stdlog.SetOutput(prevStd)
		mu.Lock()
		defer mu.Unlock()
		return buf.String()
	}
}

type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func storedSecretRow(t *testing.T, db *gorm.DB, id string) secrets.Secret {
	t.Helper()
	var s secrets.Secret
	require.NoError(t, db.Unscoped().First(&s, extTestID(t, id)).Error)
	return s
}

func TestSecretExternalID_ApplyNeverEchoesTheValue(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "test-key")
	api, db := setupTestAPI(t)
	events := recordTopics(t, api, services.TopicSecretCreated, services.TopicSecretUpdated, services.TopicSecretDeleted)
	const extID = "secrets/openai"
	const value, changed = "sk-plaintext-apply-value-1", "sk-plaintext-apply-value-2"
	logs := captureLogs(t)

	w := performRequest(api.router, http.MethodPut, secretByExt+extID, secretBody("OPENAI_EXT", value, map[string]interface{}{"managed_by": "tyk-operator"}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	created := decodeSecret(t, w)
	assert.Equal(t, extID, created.Attributes.ExternalID)
	assert.Equal(t, "$SECRET/OPENAI_EXT", created.Attributes.Value)
	assert.True(t, created.Attributes.HasValue)
	bodies := w.Body.String()
	before := storedSecretRow(t, db, created.ID)

	// A no-op: no write, no re-encryption, no event.
	for i := 0; i < 2; i++ {
		w = performRequest(api.router, http.MethodPut, secretByExt+extID, secretBody("OPENAI_EXT", value, nil))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		bodies += w.Body.String()
	}
	after := storedSecretRow(t, db, created.ID)
	assert.Equal(t, before.Value, after.Value, "the ciphertext is unchanged")
	assert.Equal(t, before.UpdatedAt, after.UpdatedAt)
	assert.Len(t, events(services.TopicSecretCreated), 1)
	assert.Empty(t, events(services.TopicSecretUpdated))

	// A new value is re-encrypted, and a $SECRET/ reference reads it.
	w = performRequest(api.router, http.MethodPut, secretByExt+extID, secretBody("OPENAI_EXT", changed, nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	bodies += w.Body.String()
	assert.NotEqual(t, before.Value, storedSecretRow(t, db, created.ID).Value)
	assert.Len(t, events(services.TopicSecretUpdated), 1)
	got, err := secrets.GetSecretByVarName(db, "OPENAI_EXT", false)
	require.NoError(t, err)
	assert.Equal(t, changed, got.Value, "a reader of the secret gets the new value")

	w = performRequest(api.router, http.MethodGet, secretByExt+extID, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	bodies += w.Body.String()
	byExtBodies := bodies // the PUT and GET by external_id answers
	w = performRequest(api.router, http.MethodGet, "/api/v1/secrets?external_id=secrets%2Fopenai", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	bodies += w.Body.String()
	assert.Contains(t, w.Body.String(), extID)

	out := logs()
	// Nor the ciphertext: PUT and GET answer the reference (DoD-11).
	// (The list answers the stored form as it always has; see the deferred
	// security bead on POST, PATCH and the list.)
	for _, ct := range []string{before.Value, storedSecretRow(t, db, created.ID).Value} {
		assert.NotContains(t, byExtBodies, ct, "a by-external-id response carried the ciphertext")
	}
	for _, v := range []string{value, changed} {
		assert.NotContains(t, bodies, v, "a response carried the value")
		assert.NotContains(t, out, v, "a log line carried the value")
	}
	for _, ev := range append(events(services.TopicSecretCreated), events(services.TopicSecretUpdated)...) {
		assert.Equal(t, extID, ev.ExternalID, "%s carries the external_id", ev.Action)
		assert.Nil(t, ev.Object, "no object, so no value or ciphertext")
		raw, _ := json.Marshal(ev)
		assert.NotContains(t, string(raw), value)
		assert.NotContains(t, string(raw), changed)
	}

	// DELETE twice, then D2: the same body creates a new secret.
	require.Equal(t, http.StatusNoContent, performRequest(api.router, http.MethodDelete, secretByExt+extID, nil).Code)
	deleted := events(services.TopicSecretDeleted)
	require.Len(t, deleted, 1)
	assert.Equal(t, extID, deleted[0].ExternalID)
	assert.Equal(t, http.StatusNoContent, performRequest(api.router, http.MethodDelete, secretByExt+extID, nil).Code)
	w = performRequest(api.router, http.MethodPut, secretByExt+extID, secretBody("OPENAI_EXT", value, nil))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.NotEqual(t, created.ID, decodeSecret(t, w).ID)
}

func TestSecretExternalID_RefusalsPostAndAdoption(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "test-key")
	api, _ := setupTestAPI(t)

	for name, b := range map[string]map[string]interface{}{
		"reference": secretBody("REF_SECRET", "$SECRET/OTHER", nil),
		"redacted":  secretBody("RED_SECRET", services.REDACTED_VALUE, nil),
		"no name":   secretBody("", "v", nil),
	} {
		w := performRequest(api.router, http.MethodPut, secretByExt+"secrets/bad", b)
		assert.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", name, w.Body.String())
	}
	assert.Equal(t, http.StatusNotFound, performRequest(api.router, http.MethodGet, secretByExt+"secrets/bad", nil).Code)

	// A name another secret has: 409.
	require.Equal(t, http.StatusCreated, performRequest(api.router, http.MethodPut, secretByExt+"secrets/a", secretBody("SHARED_NAME", "v1", nil)).Code)
	w := performRequest(api.router, http.MethodPut, secretByExt+"secrets/b", secretBody("SHARED_NAME", "v2", nil))
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	// POST with an external_id, its duplicate; adoption by PATCH.
	w = performRequest(api.router, http.MethodPost, "/api/v1/secrets", secretBody("POSTED_SECRET", "v", map[string]interface{}{"external_id": "secrets/posted"}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, "secrets/posted", decodeSecret(t, w).Attributes.ExternalID)
	w = performRequest(api.router, http.MethodPost, "/api/v1/secrets", secretBody("POSTED_SECRET_2", "v", map[string]interface{}{"external_id": "secrets/posted"}))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	w = performRequest(api.router, http.MethodPost, "/api/v1/secrets", secretBody("LEGACY_SECRET", "legacy-value", nil))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	legacy := decodeSecret(t, w)
	patch := func(attrs map[string]interface{}) *httptest.ResponseRecorder {
		return performRequest(api.router, http.MethodPatch, "/api/v1/secrets/"+legacy.ID,
			map[string]interface{}{"data": map[string]interface{}{"attributes": attrs}})
	}
	w = patch(map[string]interface{}{"external_id": "secrets/legacy"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "secrets/legacy", decodeSecret(t, w).Attributes.ExternalID)
	w = patch(map[string]interface{}{"external_id": "secrets/other"})
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	// Applying the stored value to the adopted secret is a no-op.
	w = performRequest(api.router, http.MethodPut, secretByExt+"secrets/legacy", secretBody("LEGACY_SECRET", "legacy-value", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, legacy.ID, decodeSecret(t, w).ID)
}

func TestSecretExternalID_NoKeyAndPermissions(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "")
	api, _ := setupTestAPI(t)
	w := performRequest(api.router, http.MethodPut, secretByExt+"secrets/nokey", secretBody("NOKEY", "v", nil))
	assert.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())

	path := "/api/v1/secrets/by-external-id/*external_id"
	for method, want := range map[string]authz.Permission{
		http.MethodPut:    api.routePerms[routeKey(http.MethodPatch, "/api/v1/secrets/:id")].perm,
		http.MethodGet:    api.routePerms[routeKey(http.MethodGet, "/api/v1/secrets/:id")].perm,
		http.MethodDelete: api.routePerms[routeKey(http.MethodDelete, "/api/v1/secrets/:id")].perm,
	} {
		e, ok := api.routePerms[routeKey(method, path)]
		require.True(t, ok, method)
		assert.NotEmpty(t, want, method)
		assert.Equal(t, want, e.perm, method)
	}
}

func TestSecretExternalID_NonAdminDenied(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "test-key")
	api, admin, member := setupAuthzAPI(t)
	w := apitest.PerformAuthRequest(api.router, http.MethodPut, secretByExt+"secrets/rbac", secretBody("RBAC_SECRET", "v", nil), admin.APIKey)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	for _, method := range []string{http.MethodPut, http.MethodGet, http.MethodDelete} {
		w := apitest.PerformAuthRequest(api.router, method, secretByExt+"secrets/rbac", secretBody("RBAC_SECRET", "v", nil), member.APIKey)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s: %s", method, w.Body.String())
	}
}

// The secret routes on SQLite and Postgres (CI: external-ids-api).
func TestSecretByExternalID_Postgres(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "test-key")
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		api := newExternalIDTestAPI(t, db)
		extID := "secrets/pg-" + string(e)
		name := "PG_SECRET_" + string(e)
		w := performRequest(api.router, http.MethodPut, secretByExt+extID, secretBody(name, "pg-value", nil))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		created := decodeSecret(t, w)
		before := storedSecretRow(t, db, created.ID)
		w = performRequest(api.router, http.MethodPut, secretByExt+extID, secretBody(name, "pg-value", nil))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, before.Value, storedSecretRow(t, db, created.ID).Value, "a no-op does not re-encrypt")
		require.Equal(t, http.StatusNoContent, performRequest(api.router, http.MethodDelete, secretByExt+extID, nil).Code)
		w = performRequest(api.router, http.MethodPut, secretByExt+extID, secretBody(name, "pg-value", nil))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

		concurrent := "secrets/pg-concurrent-" + string(e)
		codes := make([]int, concurrentPUTs)
		pgtest.Concurrently(concurrentPUTs, func(i int) error {
			codes[i] = performRequest(api.router, http.MethodPut, secretByExt+concurrent, secretBody("PG_CONC_"+string(e), "v", nil)).Code
			return nil
		})
		for i, code := range codes {
			assert.Contains(t, []int{http.StatusCreated, http.StatusOK}, code, "PUT %d", i)
		}
		assert.Equal(t, int64(1), pgtest.LiveRows(t, db, "secrets", concurrent, true))
	})
}
