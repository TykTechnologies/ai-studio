package services

import (
	"github.com/TykTechnologies/midsommar/v2/models"
)

// External ID variants of the catalogue create and update paths (POST,
// PATCH and PUT by external_id), and member set replacement for PUT. The
// plain CreateCatalogue/UpdateCatalogue (and Data/Tool) are unchanged.

// CatalogueAttrs are the attributes of a catalogue's create input; a
// Catalogue has only Name.
type CatalogueAttrs struct {
	Name             string
	ShortDescription string
	LongDescription  string
	Icon             string
}

// CreateCatalogueWithRef is CreateCatalogue with the catalogue's
// external_id and managed_by.
func (s *Service) CreateCatalogueWithRef(ref models.ExternalRef, name string, workspaceID uint) (*models.Catalogue, error) {
	catalogue := &models.Catalogue{Name: name, WorkspaceID: workspaceID, ExternalRef: ref}
	if err := catalogue.Create(s.DB); err != nil {
		return nil, err
	}
	return catalogue, nil
}

// UpdateCatalogueWithRef is UpdateCatalogue that also sets the external_id
// (once, while it has none) and managed_by; empty fields keep the stored
// ones.
func (s *Service) UpdateCatalogueWithRef(id uint, ref models.ExternalRef, name string) (*models.Catalogue, error) {
	catalogue, err := s.GetCatalogueByID(id)
	if err != nil {
		return nil, err
	}
	catalogue.Name = name
	setRef(&catalogue.ExternalRef, ref)
	if err := catalogue.Update(s.DB); err != nil {
		return nil, err
	}
	return catalogue, nil
}

// CreateDataCatalogueWithRef is CreateDataCatalogue with the external_id.
func (s *Service) CreateDataCatalogueWithRef(ref models.ExternalRef, attrs CatalogueAttrs, workspaceID uint) (*models.DataCatalogue, error) {
	dc := &models.DataCatalogue{
		Name: attrs.Name, ShortDescription: attrs.ShortDescription, LongDescription: attrs.LongDescription,
		Icon: attrs.Icon, WorkspaceID: workspaceID, ExternalRef: ref,
	}
	if err := dc.Create(s.DB); err != nil {
		return nil, err
	}
	return dc, nil
}

// UpdateDataCatalogueWithRef is UpdateDataCatalogue with the external_id.
func (s *Service) UpdateDataCatalogueWithRef(id uint, ref models.ExternalRef, attrs CatalogueAttrs) (*models.DataCatalogue, error) {
	dc, err := s.GetDataCatalogueByID(id)
	if err != nil {
		return nil, err
	}
	dc.Name, dc.ShortDescription, dc.LongDescription, dc.Icon = attrs.Name, attrs.ShortDescription, attrs.LongDescription, attrs.Icon
	setRef(&dc.ExternalRef, ref)
	if err := dc.Update(s.DB); err != nil {
		return nil, err
	}
	return dc, nil
}

// CreateToolCatalogueWithRef is CreateToolCatalogue with the external_id.
func (s *Service) CreateToolCatalogueWithRef(ref models.ExternalRef, attrs CatalogueAttrs, workspaceID uint) (*models.ToolCatalogue, error) {
	tc := &models.ToolCatalogue{
		Name: attrs.Name, ShortDescription: attrs.ShortDescription, LongDescription: attrs.LongDescription,
		Icon: attrs.Icon, WorkspaceID: workspaceID, ExternalRef: ref,
	}
	if err := tc.Create(s.DB); err != nil {
		return nil, err
	}
	return tc, nil
}

// UpdateToolCatalogueWithRef is UpdateToolCatalogue with the external_id.
func (s *Service) UpdateToolCatalogueWithRef(id uint, ref models.ExternalRef, attrs CatalogueAttrs) (*models.ToolCatalogue, error) {
	tc, err := s.GetToolCatalogueByID(id)
	if err != nil {
		return nil, err
	}
	tc.Name, tc.ShortDescription, tc.LongDescription, tc.Icon = attrs.Name, attrs.ShortDescription, attrs.LongDescription, attrs.Icon
	setRef(&tc.ExternalRef, ref)
	if err := tc.Update(s.DB); err != nil {
		return nil, err
	}
	return tc, nil
}

// setRef applies an update's external_id and managed_by: empty fields keep
// the stored ones (a changed external_id is refused by the model hook).
func setRef(stored *models.ExternalRef, ref models.ExternalRef) {
	if ref.ExternalID != "" {
		stored.ExternalID = ref.ExternalID
	}
	if ref.ManagedBy != "" {
		stored.ManagedBy = ref.ManagedBy
	}
}

// SetMembers replaces a set of member ids through the add and remove paths
// the member routes use: current is the stored set, want the desired one.
func SetMembers(current, want []uint, add, remove func(id uint) error) error {
	have := make(map[uint]bool, len(current))
	for _, id := range current {
		have[id] = true
	}
	keep := make(map[uint]bool, len(want))
	for _, id := range want {
		keep[id] = true
		if !have[id] {
			if err := add(id); err != nil {
				return err
			}
			have[id] = true
		}
	}
	for _, id := range current {
		if !keep[id] {
			if err := remove(id); err != nil {
				return err
			}
		}
	}
	return nil
}
