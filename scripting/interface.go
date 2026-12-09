package scripting

import (
	"sync"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// ScriptRunner manages script execution with thread safety
type ScriptRunner struct {
	mu     sync.Mutex
	source []byte
	// filter is the filter the script belongs to (NewFilterRunner), whose
	// Workspace bounds the script's scope; nil reads as the Default one.
	filter *models.Filter
}

// NewScriptRunner creates a new script runner
func NewScriptRunner(source []byte) *ScriptRunner {
	return &ScriptRunner{
		source: source,
	}
}

// ServiceInterface allows scripts to interact with system services
type ServiceInterface = services.ServiceInterface
