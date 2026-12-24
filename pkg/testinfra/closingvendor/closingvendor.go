// Package closingvendor is a vendor for tests whose clients count how often
// they are built, used and closed.
package closingvendor

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/switches"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/embeddings"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/schema"
	mockVendor "github.com/TykTechnologies/midsommar/v2/vendors/mock"
)

// Name is the vendor's name.
const Name models.Vendor = "closing-test-vendor"

// Vendor counts its clients.
type Vendor struct {
	models.LLMVendorProvider

	// Call, when set, runs during each model or embedding call.
	Call func()

	mu                              sync.Mutex
	built, closed, twice, afterStop int
}

// Register adds the vendor to switches.VendorMap until the test ends. The map
// is global, so the test must not run in parallel with others.
func Register(t testing.TB) *Vendor {
	v := &Vendor{LLMVendorProvider: mockVendor.New()}
	switches.VendorMap[Name] = func() models.LLMVendorProvider { return v }
	t.Cleanup(func() { delete(switches.VendorMap, Name) })
	return v
}

// Built is the number of clients made so far.
func (v *Vendor) Built() int { v.mu.Lock(); defer v.mu.Unlock(); return v.built }

// Closed is the number of clients closed so far.
func (v *Vendor) Closed() int { v.mu.Lock(); defer v.mu.Unlock(); return v.closed }

// Misused is the number of calls that ended on a closed client, and of clients
// closed more than once.
func (v *Vendor) Misused() int { v.mu.Lock(); defer v.mu.Unlock(); return v.twice + v.afterStop }

func (v *Vendor) ProvidesChat() bool     { return true }
func (v *Vendor) ProvidesEmbedder() bool { return true }

func (v *Vendor) GetDriver(*models.LLM, *models.LLMSettings, schema.Memory, func(context.Context, []byte) error) (llms.Model, error) {
	return v.client(), nil
}

func (v *Vendor) GetEmbedder(*models.EmbedderSpec) (*embeddings.EmbedderImpl, error) {
	return embeddings.NewEmbedder(v.client())
}

func (v *Vendor) client() *client {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.built++
	return &client{v: v}
}

type client struct {
	v      *Vendor
	closed bool
}

func (c *client) Close() error {
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	if c.closed {
		c.v.twice++
		return nil
	}
	c.closed = true
	c.v.closed++
	return nil
}

func (c *client) call() error {
	if c.v.Call != nil {
		c.v.Call()
	}
	c.v.mu.Lock()
	defer c.v.mu.Unlock()
	if c.closed {
		c.v.afterStop++
		return errors.New("the client is closed")
	}
	return nil
}

func (c *client) GenerateContent(context.Context, []llms.MessageContent, ...llms.CallOption) (*llms.ContentResponse, error) {
	if err := c.call(); err != nil {
		return nil, err
	}
	return &llms.ContentResponse{Choices: []*llms.ContentChoice{{Content: "ok"}}}, nil
}

func (c *client) Call(context.Context, string, ...llms.CallOption) (string, error) {
	return "ok", c.call()
}

func (c *client) CreateEmbedding(_ context.Context, texts []string) ([][]float32, error) {
	if err := c.call(); err != nil {
		return nil, err
	}
	return make([][]float32, len(texts)), nil
}
