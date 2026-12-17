package tokenauth

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordedEvents struct{ changed []uint }

func (r *recordedEvents) EmitTokenAuthChanged(what string, id, _ uint) {
	if what == WhatTrustDomain {
		r.changed = append(r.changed, id)
	}
}
func (r *recordedEvents) EmitTokenBindingChanged(uint, uint) {}

// TAS-84 znqr.49: trust domain CRUD validates and emits
// system.token_auth.changed, so edges get the change.
func TestTrustDomainsCRUD(t *testing.T) {
	ev := &recordedEvents{}
	td := &TrustDomains{DB: pgtest.OpenSQLite(t), Events: func() Events { return ev }}
	bundle := `{"keys":[{"kty":"EC","use":"jwt-svid","kid":"k1"}]}`
	d := &models.SPIFFETrustDomain{Name: "Prod", TrustDomain: "example.org", Audiences: []string{"gw"}, StaticBundle: bundle, Enabled: true}
	require.NoError(t, td.Create(d, 1))
	require.NotZero(t, d.ID)

	err := td.Create(&models.SPIFFETrustDomain{Name: "Dup", TrustDomain: "example.org", Audiences: []string{"gw"}, StaticBundle: bundle}, 1)
	require.ErrorIs(t, err, ErrInvalid)
	assert.Contains(t, err.Error(), "already configured")
	err = td.Create(&models.SPIFFETrustDomain{Name: "Bad", TrustDomain: "other.org", BundleSource: "https_spiffe"}, 1)
	require.ErrorIs(t, err, ErrInvalid)

	got, err := td.Get(d.ID)
	require.NoError(t, err)
	got.Audiences = []string{"gw", "gw2"}
	require.NoError(t, td.Update(got, 1))
	got, err = td.Get(d.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"gw", "gw2"}, got.Audiences)
	assert.Equal(t, d.CreatedAt.Unix(), got.CreatedAt.Unix())

	list, err := td.List()
	require.NoError(t, err)
	assert.Len(t, list, 1)

	require.NoError(t, td.Delete(d.ID, 1))
	_, err = td.Get(d.ID)
	assert.ErrorIs(t, err, ErrNotFound)
	assert.ErrorIs(t, td.Delete(d.ID, 1), ErrNotFound)
	assert.ErrorIs(t, td.Update(&models.SPIFFETrustDomain{ID: 999}, 1), ErrNotFound)

	assert.Equal(t, []uint{d.ID, d.ID, d.ID}, ev.changed, "create, update, delete; no event for a refused change")
}
