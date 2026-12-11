package models_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Profiles from before LinkExistingUsers take SSOOnlyForRegisteredUsers'
// value, once: a later run leaves an administrator's choice alone. Runs on
// SQLite and Postgres (pgtest.ForEachEngine; Postgres needs DATABASE_URL).
func TestMigrateProfiles_BackfillsLinkExistingUsers_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		// A profiles table from before link_existing_users existed.
		type legacyProfile struct {
			gorm.Model
			ProfileID                 string `gorm:"index"`
			Name                      string
			SSOOnlyForRegisteredUsers bool
			NewUserShowPortal         bool
			NewUserShowChat           bool
		}
		require.NoError(t, db.Table("profiles").AutoMigrate(&legacyProfile{}))
		for _, p := range []legacyProfile{
			{ProfileID: "registered-only", Name: "Registered only", SSOOnlyForRegisteredUsers: true},
			{ProfileID: "open", Name: "Open", SSOOnlyForRegisteredUsers: false},
		} {
			require.NoError(t, db.Table("profiles").Create(&p).Error)
		}
		require.False(t, db.Migrator().HasColumn(&models.Profile{}, "LinkExistingUsers"))

		require.NoError(t, models.MigrateProfiles(db))

		get := func(id string) models.Profile {
			var p models.Profile
			require.NoError(t, p.Get(db, id))
			return p
		}
		assert.True(t, get("registered-only").LinkExistingUsers, "a registered-users-only profile keeps linking existing accounts")
		assert.False(t, get("open").LinkExistingUsers, "any other profile stops linking existing accounts")

		// New profiles default to off. (Postgres checks the profile's
		// user exists.)
		owner := models.User{Email: "owner@example.com", Name: "Owner"}
		require.NoError(t, db.Create(&owner).Error)
		fresh := models.NewProfile()
		fresh.ProfileID, fresh.Name, fresh.SSOOnlyForRegisteredUsers = "new", "New", true
		fresh.UserID = owner.ID
		require.NoError(t, fresh.Create(db))
		assert.False(t, get("new").LinkExistingUsers)

		// A later run does not backfill again.
		require.NoError(t, db.Model(&models.Profile{}).Where("profile_id = ?", "open").
			Update("link_existing_users", true).Error)
		require.NoError(t, db.Model(&models.Profile{}).Where("profile_id = ?", "registered-only").
			Update("link_existing_users", false).Error)
		require.NoError(t, models.MigrateProfiles(db))
		assert.True(t, get("open").LinkExistingUsers)
		assert.False(t, get("registered-only").LinkExistingUsers)
	})
}
