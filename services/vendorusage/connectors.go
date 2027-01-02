package vendorusage

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// ErrInvalid is an input that is refused: a connector, a seat price or whose a
// vendor's user is. The text of such an error is for the administrator, and says
// what is wrong without ErrInvalid's own.
var ErrInvalid = errors.New("invalid input")

// ErrSameAccount is a connector that is refused because of another one of the vendor.
// It is an ErrInvalid too.
var ErrSameAccount = errors.New("the vendor has a connector already")

type inputError string

func (r inputError) Error() string        { return string(r) }
func (r inputError) Is(target error) bool { return target == ErrInvalid }

func invalid(format string, args ...any) error { return inputError(fmt.Sprintf(format, args...)) }

type conflictError struct{ inputError }

func (e conflictError) Is(target error) bool {
	return target == ErrSameAccount || e.inputError.Is(target)
}

func conflict(format string, args ...any) error {
	return conflictError{inputError(fmt.Sprintf(format, args...))}
}

// Input is what an administrator sets. In Update, nil leaves a value as it is.
type Input struct {
	Name *string
	// APIKey is the key, or $SECRET/NAME.
	APIKey *string
	Config map[string]string
	// AnotherAccount confirms, in Create, that the connector reads another account
	// than those of the vendor that exist. It is needed if no setting tells.
	AnotherAccount bool
}

// List returns all connectors.
func List(db *gorm.DB) ([]models.VendorConnector, error) {
	var out []models.VendorConnector
	return out, db.Order("vendor, id").Find(&out).Error
}

// Get returns gorm.ErrRecordNotFound for one that does not exist.
func Get(db *gorm.DB, id uint) (*models.VendorConnector, error) {
	var c models.VendorConnector
	if err := db.First(&c, id).Error; err != nil {
		return nil, err
	}
	return &c, nil
}

// Create adds a connector. The next pass of the import runs it.
func Create(db *gorm.DB, vendor string, in Input) (*models.VendorConnector, error) {
	v, ok := vendorByID(vendor)
	if !ok {
		return nil, invalid("there is no connector for this vendor")
	}
	if in.Name == nil || in.APIKey == nil {
		return nil, invalid("a name and a key are required")
	}
	c := &models.VendorConnector{Vendor: v.ID}
	if in.Config == nil {
		in.Config = map[string]string{}
	}
	if err := v.apply(c, in); err != nil {
		return nil, err
	}
	return c, db.Transaction(func(tx *gorm.DB) error {
		if err := v.onlyOne(tx, c, in.AnotherAccount); err != nil {
			return err
		}
		if err := tx.Create(c).Error; err != nil {
			return err
		}
		return c.SyncSecretReferences(tx)
	})
}

// Update changes a connector, and returns it as it was too. With another key or
// setting it runs again soon.
func Update(db *gorm.DB, id uint, in Input) (before, after *models.VendorConnector, err error) {
	return change(db, id, func(tx *gorm.DB, c *models.VendorConnector) error {
		v, ok := vendorByID(c.Vendor)
		if !ok {
			return invalid("there is no connector for this vendor")
		}
		was := v.accountID(c)
		if err := v.apply(c, in); err != nil {
			return err
		}
		if is := v.accountID(c); is != was || is == "" && in.APIKey != nil {
			if err := v.onlyOne(tx, c, true); err != nil {
				return err
			}
		}
		if v.accountID(c) != was {
			// The days that would be read again are new ones for this account. What the
			// other one had stays until then, and none of them is left out.
			if before := v.Corrected(dayOf(time.Now())).AddDate(0, 0, -1); c.ImportedThrough != nil && before.Before(dayOf(*c.ImportedThrough)) {
				c.ImportedThrough = &before
			}
		}
		if in.APIKey != nil || in.Config != nil {
			c.LastRunAt, c.LastError = nil, ""
		}
		if err := tx.Model(c).Select("name", "api_key_encrypted", "config", "last_run_at", "last_error", "imported_through").Updates(c).Error; err != nil {
			return err
		}
		return c.SyncSecretReferences(tx)
	})
}

// SetPaused pauses or resumes a connector.
func SetPaused(db *gorm.DB, id uint, paused bool) (before, after *models.VendorConnector, err error) {
	return change(db, id, func(tx *gorm.DB, c *models.VendorConnector) error {
		c.Paused = paused
		return tx.Model(c).Select("paused").Updates(c).Error
	})
}

// RunSoon has the next pass of the import run a connector.
func RunSoon(db *gorm.DB, id uint) error {
	_, _, err := change(db, id, func(tx *gorm.DB, c *models.VendorConnector) error {
		if c.Paused {
			return invalid("the connector is paused")
		}
		c.LastRunAt = nil
		return tx.Model(c).Select("last_run_at").Updates(c).Error
	})
	return err
}

// Delete removes a connector and what it imported.
func Delete(db *gorm.DB, id uint) (*models.VendorConnector, error) {
	before, _, err := change(db, id, func(tx *gorm.DB, c *models.VendorConnector) error {
		if err := tx.Where("connector_id = ?", c.ID).Delete(&models.VendorUsageDay{}).Error; err != nil {
			return err
		}
		if err := c.ClearSecretReferences(tx); err != nil {
			return err
		}
		return tx.Delete(c).Error
	})
	return before, err
}

// Test asks the vendor whether a connector works.
func Test(ctx context.Context, c *models.VendorConnector) error {
	v, ok := vendorByID(c.Vendor)
	if !ok {
		return errUnknownVendor
	}
	a, err := v.account(c)
	if err != nil {
		return err
	}
	return v.Test(ctx, a, dayOf(time.Now()).Add(-v.Delay).AddDate(0, 0, -1))
}

func change(db *gorm.DB, id uint, do func(tx *gorm.DB, c *models.VendorConnector) error) (before, after *models.VendorConnector, err error) {
	err = db.Transaction(func(tx *gorm.DB) error {
		if after, err = Get(tx.Clauses(clause.Locking{Strength: "UPDATE"}), id); err != nil {
			return err
		}
		old := *after
		old.Config = maps.Clone(after.Config)
		before = &old
		return do(tx, after)
	})
	if err != nil {
		return nil, nil, err
	}
	return before, after, nil
}

// apply checks an input and sets it on c.
func (v Vendor) apply(c *models.VendorConnector, in Input) error {
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" || utf8.RuneCountInString(name) > 255 {
			return invalid("the name must have 1 to 255 characters")
		}
		c.Name = name
	}
	if in.Config != nil {
		config := models.JSONMap{}
		for _, key := range slices.Sorted(maps.Keys(in.Config)) {
			i := slices.IndexFunc(v.Config, func(f Field) bool { return f.Key == key })
			if i < 0 {
				// The key is not repeated: it can be a credential in the wrong place.
				return invalid("%s has no such setting; it takes %s", v.Name, v.settings())
			}
			value := strings.TrimSpace(in.Config[key])
			if value == "" && v.Config[i].Switch {
				continue
			}
			if !v.Config[i].Pattern.MatchString(value) || credentialLike(value) {
				return invalid("the value of %s is not accepted. Settings are stored in clear, so a credential is refused", key)
			}
			config[key] = value
		}
		for _, f := range v.Config {
			if config[f.Key] == nil && !f.Switch {
				return invalid("%s is required", f.Key)
			}
		}
		c.Config = config
	}
	if in.APIKey != nil {
		key := strings.TrimSpace(*in.APIKey)
		if !secrets.IsReference(key) {
			if err := v.CheckKey(key); err != nil {
				return invalid("%s", err)
			}
		}
		if err := c.SetAPIKey(key); err != nil {
			if errors.Is(err, models.ErrVendorKeyUnusable) {
				return err
			}
			return invalid("%s", err)
		}
	}
	return nil
}

// accountID is the vendor's account that a connector reads, "" if no setting tells.
func (v Vendor) accountID(c *models.VendorConnector) string {
	for _, f := range v.Config {
		if f.Account {
			id, _ := c.Config[f.Key].(string)
			return strings.ToLower(id)
		}
	}
	return ""
}

// onlyOne refuses a connector for an account that another one reads, paused or not.
// If no setting tells the account, it refuses another's key, and any second connector
// without a confirmation. tx must go on to store c.
func (v Vendor) onlyOne(tx *gorm.DB, c *models.VendorConnector, confirmed bool) error {
	// SQLite has one writer at a time anyway.
	if tx.Dialector.Name() == "postgres" {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", "vendor-connectors:"+v.ID).Error; err != nil {
			return err
		}
	}
	others, err := List(tx.Where("vendor = ? AND id <> ?", v.ID, c.ID))
	if err != nil {
		return err
	}
	if account := v.accountID(c); account != "" {
		for _, o := range others {
			if v.accountID(&o) == account {
				return conflict("%q already reads this account. To use another key, change the key of that connector", o.Name)
			}
		}
		return nil
	}
	same := sameKey(tx, c)
	for _, o := range others {
		if same(&o) {
			return conflict("%q already has this key. Two connectors for one account would count its use and cost twice", o.Name)
		}
	}
	if len(others) > 0 && !confirmed {
		return conflict("%q is already a connector for this vendor. To use another key, change the key of that connector. If this is another account of the vendor, confirm it with another_account", others[0].Name)
	}
	return nil
}

// sameKey returns what tells whether a connector has the key of c. Keys are compared
// by their values, also of secrets.
func sameKey(tx *gorm.DB, c *models.VendorConnector) func(o *models.VendorConnector) bool {
	read := func(c *models.VendorConnector) (ref, key string) {
		ref, err := c.APIKey()
		if err != nil {
			return "", ""
		}
		key = ref
		if name, ok := strings.CutPrefix(ref, secrets.SecretRefPrefix); ok {
			s, err := secrets.GetSecretByVarName(tx, name, false)
			if err != nil {
				return ref, ""
			}
			key = s.Value
		} else {
			key = secrets.ResolveRef(ref)
		}
		if secrets.CheckCredential(key) != nil {
			return ref, ""
		}
		return ref, strings.TrimSpace(key)
	}
	ref, key := read(c)
	return func(o *models.VendorConnector) bool {
		oRef, oKey := read(o)
		return ref != "" && ref == oRef || key != "" && key == oKey
	}
}

// SameAccount returns connectors that read the same account of a vendor, as far as
// their settings tell. What they import counts more than once.
func SameAccount(connectors []models.VendorConnector) [][]models.VendorConnector {
	type account struct{ vendor, id string }
	by, order := map[account][]models.VendorConnector{}, []account{}
	for _, c := range connectors {
		v, _ := vendorByID(c.Vendor)
		a := account{c.Vendor, v.accountID(&c)}
		if a.id == "" {
			continue
		}
		if by[a] == nil {
			order = append(order, a)
		}
		by[a] = append(by[a], c)
	}
	var out [][]models.VendorConnector
	for _, a := range order {
		if len(by[a]) > 1 {
			out = append(out, by[a])
		}
	}
	return out
}

func (v Vendor) settings() string {
	if len(v.Config) == 0 {
		return "none"
	}
	var keys []string
	for _, f := range v.Config {
		keys = append(keys, f.Key)
	}
	return strings.Join(keys, ", ")
}

var (
	credentialStart = regexp.MustCompile(`(?i)^(\$(SECRET|ENV|ENC)/|bearer |basic |sk[-_]|gh[a-z]_|github_pat_|xai-|key[-_]|eyJ|AKIA|ASIA|-----BEGIN)|://[^/]*@`)
	longToken       = regexp.MustCompile(`[A-Za-z0-9+/=_]{32,}`)
)

// credentialLike reports whether a value looks like a key or a token. An id with
// dashes, such as a UUID, does not.
func credentialLike(value string) bool {
	return credentialStart.MatchString(value) || longToken.MatchString(value)
}

var (
	errUnknownVendor = errors.New("this release of AI Studio has no connector for the vendor")
	errKey           = errors.New("the key cannot be read: its secret does not exist or has no value, or TYK_AI_SECRET_KEY has changed. Set the key again")
)

// account is what reads the API of the connector's vendor.
func (v Vendor) account(c *models.VendorConnector) (*Account, error) {
	stored, err := c.APIKey()
	if err != nil {
		return nil, errKey
	}
	key := strings.TrimSpace(secrets.ResolveRef(stored))
	if key == "" || secrets.CheckCredential(key) != nil {
		return nil, errKey
	}
	if err := v.CheckKey(key); err != nil {
		return nil, err
	}
	config := map[string]string{}
	for k, value := range c.Config {
		config[k], _ = value.(string)
	}
	return newAccount(v, key, config), nil
}
