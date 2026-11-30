package models

import "github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"

const DefaultCatalogueName = "Default"

type Catalogue struct {
	gorm.Model
	ID uint `json:"id" gorm:"primary_key"`

	// WorkspaceID is the Workspace that owns the object (Workspace); 0 reads
	// as the Default workspace (EffectiveWorkspaceID).
	WorkspaceID uint `json:"workspace_id" gorm:"not null;default:0;index"`

	// ExternalRef: the caller-defined external_id and managed_by
	// (external_ref.go).
	ExternalRef

	Name string `json:"name"`
	LLMs []LLM  `gorm:"many2many:catalogue_llms;"`
	// ModelRouters are published in LLM catalogues alongside the LLMs they
	// route to (Enterprise).
	ModelRouters []ModelRouter `json:"-" gorm:"many2many:catalogue_model_routers;"`
	// SemanticRouters are published the same way (Enterprise).
	SemanticRouters []SemanticRouter `json:"-" gorm:"many2many:catalogue_semantic_routers;"`
}

type Catalogues []Catalogue

func NewCatalogue() *Catalogue {
	return &Catalogue{}
}

// Add this new method
func (c *Catalogue) LLMNames() []string {
	names := make([]string, len(c.LLMs))
	for i, llm := range c.LLMs {
		names[i] = llm.Name
	}
	return names
}

func (c *Catalogue) Get(db *gorm.DB, id uint) error {
	return db.Preload("LLMs", func(db *gorm.DB) *gorm.DB {
		return db.Where("active = ?", true)
	}).First(c, id).Error
}

func (c *Catalogue) Create(db *gorm.DB) error {
	return db.Create(c).Error
}

func (c *Catalogue) Update(db *gorm.DB) error {
	return db.Save(c).Error
}

func (c *Catalogue) Delete(db *gorm.DB) error {
	return db.Delete(c).Error
}

func (c *Catalogue) AddLLM(db *gorm.DB, llm *LLM) error {
	return db.Model(c).Association("LLMs").Append(llm)
}

func (c *Catalogue) RemoveLLM(db *gorm.DB, llm *LLM) error {
	return db.Model(c).Association("LLMs").Delete(llm)
}

func (c *Catalogue) GetCatalogueLLMs(db *gorm.DB) error {
	return db.Model(c).Association("LLMs").Find(&c.LLMs)
}

func (c *Catalogues) GetAll(db *gorm.DB, pageSize int, pageNumber int, all bool, scopes ...func(*gorm.DB) *gorm.DB) (int64, int, error) {
	var totalCount int64
	query := db.Model(&Catalogue{})

	// Optional search/sort scopes (services.ListOptions); applied before the
	// count so X-Total-Count reflects the filtered set.
	for _, scope := range scopes {
		query = scope(query)
	}
	if err := query.Count(&totalCount).Error; err != nil {
		return 0, 0, err
	}

	totalPages := int(totalCount) / pageSize
	if int(totalCount)%pageSize != 0 {
		totalPages++
	}

	if !all {
		offset := (pageNumber - 1) * pageSize
		query = query.Offset(offset).Limit(pageSize)
	}

	err := query.Preload("LLMs").Find(c).Error
	return totalCount, totalPages, err
}

func (c *Catalogues) GetByNameStub(db *gorm.DB, stub string) error {
	return db.Preload("LLMs").Where("name LIKE ?", stub+"%").Find(c).Error
}

// GetOrCreateDefaultCatalogue finds or creates the Default LLM catalogue by name
// This is safe for databases where auto-increment has been reset or cleared
func GetOrCreateDefaultCatalogue(db *gorm.DB) (*Catalogue, error) {
	var catalogue Catalogue
	err := db.Where("name = ?", DefaultCatalogueName).First(&catalogue).Error

	if err == gorm.ErrRecordNotFound {
		// Create Default catalogue
		catalogue = Catalogue{Name: DefaultCatalogueName}
		err = db.Create(&catalogue).Error
	}

	return &catalogue, err
}

// IsDefault checks if this catalogue is the default catalogue
func (c *Catalogue) IsDefault() bool {
	return c.Name == DefaultCatalogueName
}
