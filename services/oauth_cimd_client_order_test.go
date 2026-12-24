package services

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthcimd"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Two fetches of one document can finish in either order: the row holds the
// one that began last, and the other's caller gets that row.
func TestSaveCIMDClient_OlderFetchFinishesLast(t *testing.T) {
	nativeStoreDBs(t, testCIMDOlderFetch)
}

func testCIMDOlderFetch(t *testing.T, db *gorm.DB) {
	require.NoError(t, db.AutoMigrate(&models.User{}, &models.OAuthClient{}))
	svc := NewOAuthClientService(db)
	doc := func(name string) *oauthcimd.Document {
		return &oauthcimd.Document{ClientID: "https://client.example.com/c.json", ClientName: name,
			RedirectURIs: []string{"https://client.example.com/cb"}, GrantTypes: []string{"authorization_code"}, TokenEndpointAuthMethod: "none"}
	}
	save := func(name string, at time.Time) *models.OAuthClient {
		t.Helper()
		c, err := svc.SaveCIMDClient(doc(name), at)
		require.NoError(t, err)
		return c
	}
	now := time.Now()

	first := save("new", now.Add(-time.Minute))
	require.WithinDuration(t, now.Add(-time.Minute), first.UpdatedAt, time.Millisecond, "the age counts from the fetch")
	late := save("old", now.Add(-2*time.Minute))
	require.Equal(t, "new", late.ClientName, "an older fetch does not replace a newer one")
	require.WithinDuration(t, now.Add(-time.Minute), late.UpdatedAt, time.Millisecond)
	require.Equal(t, "same time", save("same time", now.Add(-time.Minute)).ClientName)

	// Stored before the clock was set back: replaced, not kept until the
	// clock catches up.
	require.NoError(t, db.Model(first).UpdateColumn("updated_at", now.Add(24*time.Hour).UTC()).Error)
	require.Equal(t, "after the clock", save("after the clock", now).ClientName)

	// A deleted row is revived by any fetch.
	require.NoError(t, db.Delete(first).Error)
	require.Equal(t, "revived", save("revived", now.Add(-time.Hour)).ClientName)
}
