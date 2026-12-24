package services

import (
	"reflect"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/models/extref"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
)

// System event topics for CRUD operations
const (
	// LLM events
	TopicLLMCreated = "system.llm.created"
	TopicLLMUpdated = "system.llm.updated"
	TopicLLMDeleted = "system.llm.deleted"

	// App events
	TopicAppCreated  = "system.app.created"
	TopicAppUpdated  = "system.app.updated"
	TopicAppDeleted  = "system.app.deleted"
	TopicAppApproved                = "system.app.approved"
	TopicAppPluginResourcesChanged  = "system.app.plugin_resources.changed"
	// TopicAppPromptTemplatesChanged: an App's trusted prompt templates
	// changed (proposed, edited, approved, retired, deleted). The approved
	// ones travel in the edge snapshot, so edges become pending. Payload
	// object: nil; object_id is the App.
	TopicAppPromptTemplatesChanged = "system.app.prompt_templates.changed"
	// TopicAppGuardrailExceptionsChanged: an App's guardrail exceptions
	// changed (proposed, edited, approved, retired, deleted, lapsed). The
	// approved ones travel in the edge snapshot, so edges become pending.
	// Payload object: nil; object_id is the App.
	TopicAppGuardrailExceptionsChanged = "system.app.guardrail_exceptions.changed"
	// TopicRateLimitSettingsChanged: a namespace's rate-limit settings
	// were saved or deleted. They travel in the edge snapshot, so edges
	// become pending. Payload object: {"namespace": ns} ("" is the
	// default row); object_id is 0.
	TopicRateLimitSettingsChanged = "system.rate_limit_settings.changed"
	// TopicProjectSettingsChanged: the projects settings (require_project,
	// personal_keys_enabled) were saved. They travel in the edge snapshot,
	// so edges become pending. Payload object: nil; object_id is 0.
	TopicProjectSettingsChanged = "system.project_settings.changed"
	// TopicLedgerSettingsChanged: the context ledger's settings were saved.
	// Whether it is on travels in the edge snapshot, so edges become
	// pending. Payload object: nil; object_id is 0.
	TopicLedgerSettingsChanged = "system.ledger_settings.changed"
	// TopicAgentTypesChanged: a custom agent type was created, changed or
	// deleted. How they are recognised travels in the edge snapshot, so
	// edges become pending. Payload object: {"id": id}; object_id is 0.
	TopicAgentTypesChanged = "system.agent_types.changed"
	// TopicTokenAuthChanged: token authentication configuration changed
	// (issuers, settings, template mappings or an endpoint's attachment).
	// Issuers, settings and attachments travel in the edge snapshot, so
	// edges become pending. Payload object: {"what": kind}; object_id is
	// the changed row's id, if it has one.
	TopicTokenAuthChanged = "system.token_auth.changed"
	// TopicTokenBindingsChanged: an App's token binding was set or removed.
	// Bindings reach edges in the binding table, not the snapshot. Payload
	// object: nil; object_id is the App.
	TopicTokenBindingsChanged = "system.token_bindings.changed"
	// TopicTokenUserLinksChanged: a token subject was linked to a user or
	// unlinked (TAS-84 znqr.27); edges get the namespace's links again.
	TopicTokenUserLinksChanged = "system.token_user_links.changed"

	// Datasource events
	TopicDatasourceCreated = "system.datasource.created"
	TopicDatasourceUpdated = "system.datasource.updated"
	TopicDatasourceDeleted = "system.datasource.deleted"

	// User events
	TopicUserCreated = "system.user.created"
	TopicUserUpdated = "system.user.updated"
	TopicUserDeleted = "system.user.deleted"

	// Group events
	TopicGroupCreated = "system.group.created"
	TopicGroupUpdated = "system.group.updated"
	TopicGroupDeleted = "system.group.deleted"

	// Tool events
	TopicToolCreated = "system.tool.created"
	TopicToolUpdated = "system.tool.updated"
	TopicToolDeleted = "system.tool.deleted"

	// Filter events
	TopicFilterCreated = "system.filter.created"
	TopicFilterUpdated = "system.filter.updated"
	TopicFilterDeleted = "system.filter.deleted"

	// Plugin events
	TopicPluginCreated = "system.plugin.created"
	TopicPluginUpdated = "system.plugin.updated"
	TopicPluginDeleted = "system.plugin.deleted"

	// ModelPrice events
	TopicModelPriceCreated = "system.model_price.created"
	TopicModelPriceUpdated = "system.model_price.updated"
	TopicModelPriceDeleted = "system.model_price.deleted"

	// ModelRouter events
	TopicModelRouterCreated = "system.model_router.created"
	TopicModelRouterUpdated = "system.model_router.updated"
	TopicModelRouterDeleted = "system.model_router.deleted"

	// SemanticRouter events
	TopicSemanticRouterCreated = "system.semantic_router.created"
	TopicSemanticRouterUpdated = "system.semantic_router.updated"
	TopicSemanticRouterDeleted = "system.semantic_router.deleted"

	// Embedder events. The payload object is the embedder with its key
	// redacted.
	TopicEmbedderCreated = "system.embedder.created"
	TopicEmbedderUpdated = "system.embedder.updated"
	TopicEmbedderDeleted = "system.embedder.deleted"

	// Governed metadata events (Enterprise). Payload object: {object_type, object_id, values, validation_status, source}
	TopicGovernedMetadataUpdated = "system.governed_metadata.updated"
	TopicGovernedMetadataDeleted = "system.governed_metadata.deleted"

	// Secret events. The payload never carries the secret: no object, only
	// its ID. Edges get referenced values in their snapshot, so a change
	// makes them pending.
	TopicSecretCreated = "system.secret.created"
	TopicSecretUpdated = "system.secret.updated"
	TopicSecretDeleted = "system.secret.deleted"
)

// ObjectEventPayload is the standard payload for all system CRUD events
type ObjectEventPayload struct {
	ObjectType string      `json:"object_type"` // "llm", "app", "datasource", "user", "group", "tool"
	Action     string      `json:"action"`      // "created", "updated", "deleted", "approved"
	ObjectID   uint        `json:"object_id"`   // ID of the affected object
	UserID     uint        `json:"user_id"`     // User who performed the action (0 if system/unknown)
	Timestamp  time.Time   `json:"timestamp"`   // When the event occurred
	Object     interface{} `json:"object"`      // The full object (for create/update, nil for delete)
	// ExternalID is the object's caller-defined external_id
	// (models.ExternalRef), when the event's object carries one, so
	// watchers can correlate events with their manifests. Additive.
	ExternalID string `json:"external_id,omitempty"`
	// Kind is an App's kind (app, project_member, agent) on system.app.*
	// events, deleted included. Additive.
	Kind string `json:"kind,omitempty"`
}

// SystemEventEmitter provides a clean interface for emitting system events
type SystemEventEmitter struct {
	bus    eventbridge.Bus
	nodeID string
	// pluginSecrets returns the secret-field classifiers of plugin
	// commands (PluginService.ConfigSecretsForCommands); nil classifies by
	// key name. See redactPluginForEvent.
	pluginSecrets func(commands []string) map[string]*PluginConfigSecrets
}

// SetPluginSecrets sets the source of the plugins' secret-field classifiers
// used to redact the plugin a plugin event carries.
func (e *SystemEventEmitter) SetPluginSecrets(source func(commands []string) map[string]*PluginConfigSecrets) {
	if e != nil {
		e.pluginSecrets = source
	}
}

// redactPluginForEvent is the plugin a system.plugin.* event carries: a copy
// with the secret fields of its configuration redacted
// (plugin_config_redaction.go), since the payload reaches every subscribed
// plugin and the cluster_events table. Done here so no caller can forget.
// Anything that is not a plugin is passed through.
func (e *SystemEventEmitter) redactPluginForEvent(object interface{}) interface{} {
	var plugin models.Plugin
	switch p := object.(type) {
	case *models.Plugin:
		if p == nil {
			return object
		}
		plugin = *p
	case models.Plugin:
		plugin = p
	default:
		return object
	}
	plugin.Config = e.pluginSecretsFor(plugin.Command)[plugin.Command].RedactPluginConfig(plugin.Config)
	return &plugin
}

func (e *SystemEventEmitter) pluginSecretsFor(commands ...string) map[string]*PluginConfigSecrets {
	if e == nil || e.pluginSecrets == nil || len(commands) == 0 {
		return nil // a nil classifier classifies by key name
	}
	return e.pluginSecrets(commands)
}

// NewSystemEventEmitter creates a new SystemEventEmitter
func NewSystemEventEmitter(bus eventbridge.Bus, nodeID string) *SystemEventEmitter {
	if nodeID == "" {
		nodeID = "control"
	}
	return &SystemEventEmitter{
		bus:    bus,
		nodeID: nodeID,
	}
}

// EmitObjectEvent emits a system event for an object CRUD operation
func (e *SystemEventEmitter) EmitObjectEvent(topic string, objectType string, action string, objectID uint, userID uint, object interface{}) {
	if e == nil || e.bus == nil {
		return // Silently skip if not configured
	}

	payload := ObjectEventPayload{
		ObjectType: objectType,
		Action:     action,
		ObjectID:   objectID,
		UserID:     userID,
		Timestamp:  time.Now().UTC(),
		Object:     object,
	}
	if h, ok := object.(extref.Holder); ok && !isNilPointer(object) {
		payload.ExternalID = h.GetExternalRef().ExternalID
	}
	if app, ok := object.(*models.App); ok && app != nil {
		payload.Kind = app.Kind
	}
	e.publish(topic, payload)
}

// publish sends a system event on the local bus.
func (e *SystemEventEmitter) publish(topic string, payload ObjectEventPayload) {
	if err := eventbridge.PublishLocal(e.bus, e.nodeID, topic, payload); err != nil {
		logger.Warnf("Failed to emit system event %s: %v", topic, err)
	} else {
		logger.Debugf("Emitted system event: topic=%s object_type=%s action=%s object_id=%d", topic, payload.ObjectType, payload.Action, payload.ObjectID)
	}
}

// EmitObjectDeleted emits system.<objectType>.deleted for an object deleted
// by its external_id (the by-external-id DELETE routes): like the
// per-type delete emitters, with no object, plus the external_id so
// watchers can correlate the delete with its manifest.
func (e *SystemEventEmitter) EmitObjectDeleted(objectType string, objectID, userID uint, externalID string) {
	e.EmitObjectEventWithExternalID("system."+objectType+".deleted", objectType, "deleted", objectID, userID, externalID)
}

// EmitObjectEventWithExternalID emits an object event whose payload
// carries the external_id but not the object: the by-external-id deletes,
// and the applies of types whose events never carry the object (secrets).
func (e *SystemEventEmitter) EmitObjectEventWithExternalID(topic, objectType, action string, objectID, userID uint, externalID string) {
	if e == nil || e.bus == nil {
		return
	}
	payload := ObjectEventPayload{
		ObjectType: objectType,
		Action:     action,
		ObjectID:   objectID,
		UserID:     userID,
		Timestamp:  time.Now().UTC(),
		ExternalID: externalID,
	}
	if err := eventbridge.PublishLocal(e.bus, e.nodeID, topic, payload); err != nil {
		logger.Warnf("Failed to emit system event %s: %v", topic, err)
	}
}

// PublishLocal publishes payload on topic on this node's bus (DirLocal),
// for events that are not object CRUD (guardrail alerts).
func (e *SystemEventEmitter) PublishLocal(topic string, payload interface{}) error {
	if e == nil || e.bus == nil {
		return nil
	}
	return eventbridge.PublishLocal(e.bus, e.nodeID, topic, payload)
}

// Convenience methods for each object type

// EmitLLMCreated emits an event when an LLM is created
func (e *SystemEventEmitter) EmitLLMCreated(llm interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicLLMCreated, "llm", "created", objectID, userID, redactForEvent(llm))
}

// EmitLLMUpdated emits an event when an LLM is updated
func (e *SystemEventEmitter) EmitLLMUpdated(llm interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicLLMUpdated, "llm", "updated", objectID, userID, redactForEvent(llm))
}

// redactForEvent is the LLM, tool, datasource, user, filter, App or group an
// event carries: its
// credentials redacted (models.RedactObjectCredentials), since the payload
// reaches every subscribed plugin and the cluster_events table. Done here so
// no caller can forget.
func redactForEvent(object interface{}) interface{} {
	return models.RedactObjectCredentials(object)
}

// EmitLLMDeleted emits an event when an LLM is deleted
func (e *SystemEventEmitter) EmitLLMDeleted(objectID uint, userID uint) {
	e.EmitObjectEvent(TopicLLMDeleted, "llm", "deleted", objectID, userID, nil)
}

// EmitAppCreated emits an event when an App is created
func (e *SystemEventEmitter) EmitAppCreated(app interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicAppCreated, "app", "created", objectID, userID, redactForEvent(app))
}

// EmitAppUpdated emits an event when an App is updated
func (e *SystemEventEmitter) EmitAppUpdated(app interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicAppUpdated, "app", "updated", objectID, userID, redactForEvent(app))
}

// EmitAppDeleted emits an event when an App is deleted
func (e *SystemEventEmitter) EmitAppDeleted(objectID uint, userID uint) {
	e.EmitAppDeletedOfKind(objectID, userID, "", "")
}

// EmitAppDeletedOfKind emits system.app.deleted with the deleted App's kind
// (and external_id, when deleted by it).
func (e *SystemEventEmitter) EmitAppDeletedOfKind(objectID, userID uint, kind, externalID string) {
	if e == nil || e.bus == nil {
		return
	}
	e.publish(TopicAppDeleted, ObjectEventPayload{ObjectType: "app", Action: "deleted", ObjectID: objectID,
		UserID: userID, Timestamp: time.Now().UTC(), Kind: kind, ExternalID: externalID})
}

// EmitAppApproved emits an event when an App is approved (credential activated)
func (e *SystemEventEmitter) EmitAppApproved(app interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicAppApproved, "app", "approved", objectID, userID, redactForEvent(app))
}

// EmitAppPromptTemplatesChanged emits an event when an App's trusted prompt
// templates change.
func (e *SystemEventEmitter) EmitAppPromptTemplatesChanged(appID uint) {
	e.EmitObjectEvent(TopicAppPromptTemplatesChanged, "app", "prompt_templates_changed", appID, 0, nil)
}

// EmitAppGuardrailExceptionsChanged emits an event when an App's guardrail
// exceptions change.
func (e *SystemEventEmitter) EmitAppGuardrailExceptionsChanged(appID uint) {
	e.EmitObjectEvent(TopicAppGuardrailExceptionsChanged, "app", "guardrail_exceptions_changed", appID, 0, nil)
}

// EmitRateLimitSettingsChanged emits an event when a namespace's
// rate-limit settings change.
func (e *SystemEventEmitter) EmitRateLimitSettingsChanged(namespace string) {
	e.EmitObjectEvent(TopicRateLimitSettingsChanged, "rate_limit_settings", "changed", 0, 0, map[string]string{"namespace": namespace})
}

// EmitProjectSettingsChanged emits an event when the projects settings
// are saved.
func (e *SystemEventEmitter) EmitProjectSettingsChanged(userID uint) {
	e.EmitObjectEvent(TopicProjectSettingsChanged, "project_settings", "changed", 0, userID, nil)
}

// EmitLedgerSettingsChanged emits an event when the context ledger's settings
// are saved.
func (e *SystemEventEmitter) EmitLedgerSettingsChanged(userID uint) {
	e.EmitObjectEvent(TopicLedgerSettingsChanged, "ledger_settings", "changed", 0, userID, nil)
}

// EmitAgentTypesChanged emits an event when a custom agent type changes.
func (e *SystemEventEmitter) EmitAgentTypesChanged(id string, userID uint) {
	e.EmitObjectEvent(TopicAgentTypesChanged, "agent_type", "changed", 0, userID, map[string]string{"id": id})
}

// EmitTokenAuthChanged emits an event when token authentication
// configuration changes; what names the kind (issuer, settings,
// template_mapping, or an endpoint type).
func (e *SystemEventEmitter) EmitTokenAuthChanged(what string, objectID, userID uint) {
	e.EmitObjectEvent(TopicTokenAuthChanged, "token_auth", "changed", objectID, userID, map[string]string{"what": what})
}

// EmitTokenBindingChanged emits an event when an App's token binding is
// set or removed.
func (e *SystemEventEmitter) EmitTokenBindingChanged(appID, userID uint) {
	e.EmitObjectEvent(TopicTokenBindingsChanged, "app", "token_binding_changed", appID, userID, nil)
}

// EmitTokenUserLinksChanged emits an event when a token subject is linked to
// userID or unlinked from it.
func (e *SystemEventEmitter) EmitTokenUserLinksChanged(userID, actorID uint) {
	e.EmitObjectEvent(TopicTokenUserLinksChanged, "user", "token_user_link_changed", userID, actorID, nil)
}

// EmitAppPluginResourcesChanged emits an event when plugin resources on an App change.
// This fires after SetAppPluginResources() completes, so subscribers see the final state.
func (e *SystemEventEmitter) EmitAppPluginResourcesChanged(appID uint, userID uint) {
	e.EmitObjectEvent(TopicAppPluginResourcesChanged, "app", "plugin_resources_changed", appID, userID, nil)
}

// EmitDatasourceCreated emits an event when a Datasource is created
func (e *SystemEventEmitter) EmitDatasourceCreated(datasource interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicDatasourceCreated, "datasource", "created", objectID, userID, redactForEvent(datasource))
}

// EmitDatasourceUpdated emits an event when a Datasource is updated
func (e *SystemEventEmitter) EmitDatasourceUpdated(datasource interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicDatasourceUpdated, "datasource", "updated", objectID, userID, redactForEvent(datasource))
}

// EmitDatasourceDeleted emits an event when a Datasource is deleted
func (e *SystemEventEmitter) EmitDatasourceDeleted(objectID uint, userID uint) {
	e.EmitObjectEvent(TopicDatasourceDeleted, "datasource", "deleted", objectID, userID, nil)
}

// EmitUserCreated emits an event when a User is created
func (e *SystemEventEmitter) EmitUserCreated(user interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicUserCreated, "user", "created", objectID, userID, redactForEvent(user))
}

// EmitUserUpdated emits an event when a User is updated
func (e *SystemEventEmitter) EmitUserUpdated(user interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicUserUpdated, "user", "updated", objectID, userID, redactForEvent(user))
}

// EmitUserDeleted emits an event when a User is deleted
func (e *SystemEventEmitter) EmitUserDeleted(objectID uint, userID uint) {
	e.EmitObjectEvent(TopicUserDeleted, "user", "deleted", objectID, userID, nil)
}

// EmitGroupCreated emits an event when a Group is created
func (e *SystemEventEmitter) EmitGroupCreated(group interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicGroupCreated, "group", "created", objectID, userID, redactForEvent(group))
}

// EmitGroupUpdated emits an event when a Group is updated
func (e *SystemEventEmitter) EmitGroupUpdated(group interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicGroupUpdated, "group", "updated", objectID, userID, redactForEvent(group))
}

// EmitGroupDeleted emits an event when a Group is deleted
func (e *SystemEventEmitter) EmitGroupDeleted(objectID uint, userID uint) {
	e.EmitObjectEvent(TopicGroupDeleted, "group", "deleted", objectID, userID, nil)
}

// EmitToolCreated emits an event when a Tool is created
func (e *SystemEventEmitter) EmitToolCreated(tool interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicToolCreated, "tool", "created", objectID, userID, redactForEvent(tool))
}

// EmitToolUpdated emits an event when a Tool is updated
func (e *SystemEventEmitter) EmitToolUpdated(tool interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicToolUpdated, "tool", "updated", objectID, userID, redactForEvent(tool))
}

// EmitToolDeleted emits an event when a Tool is deleted
func (e *SystemEventEmitter) EmitToolDeleted(objectID uint, userID uint) {
	e.EmitObjectEvent(TopicToolDeleted, "tool", "deleted", objectID, userID, nil)
}

// EmitFilterCreated emits an event when a Filter is created
func (e *SystemEventEmitter) EmitFilterCreated(filter interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicFilterCreated, "filter", "created", objectID, userID, redactForEvent(filter))
}

// EmitFilterUpdated emits an event when a Filter is updated
func (e *SystemEventEmitter) EmitFilterUpdated(filter interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicFilterUpdated, "filter", "updated", objectID, userID, redactForEvent(filter))
}

// EmitFilterDeleted emits an event when a Filter is deleted
func (e *SystemEventEmitter) EmitFilterDeleted(objectID uint, userID uint) {
	e.EmitObjectEvent(TopicFilterDeleted, "filter", "deleted", objectID, userID, nil)
}

// EmitPluginCreated emits an event when a Plugin is created
func (e *SystemEventEmitter) EmitPluginCreated(plugin interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicPluginCreated, "plugin", "created", objectID, userID, e.redactPluginForEvent(plugin))
}

// EmitPluginUpdated emits an event when a Plugin is updated
func (e *SystemEventEmitter) EmitPluginUpdated(plugin interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicPluginUpdated, "plugin", "updated", objectID, userID, e.redactPluginForEvent(plugin))
}

// EmitPluginDeleted emits an event when a Plugin is deleted
func (e *SystemEventEmitter) EmitPluginDeleted(objectID uint, userID uint) {
	e.EmitObjectEvent(TopicPluginDeleted, "plugin", "deleted", objectID, userID, nil)
}

// EmitModelPriceCreated emits an event when a ModelPrice is created
func (e *SystemEventEmitter) EmitModelPriceCreated(price interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicModelPriceCreated, "model_price", "created", objectID, userID, price)
}

// EmitModelPriceUpdated emits an event when a ModelPrice is updated
func (e *SystemEventEmitter) EmitModelPriceUpdated(price interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicModelPriceUpdated, "model_price", "updated", objectID, userID, price)
}

// EmitModelPriceDeleted emits an event when a ModelPrice is deleted
func (e *SystemEventEmitter) EmitModelPriceDeleted(objectID uint, userID uint) {
	e.EmitObjectEvent(TopicModelPriceDeleted, "model_price", "deleted", objectID, userID, nil)
}

// EmitModelRouterCreated emits an event when a ModelRouter is created
func (e *SystemEventEmitter) EmitModelRouterCreated(router interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicModelRouterCreated, "model_router", "created", objectID, userID, router)
}

// EmitModelRouterUpdated emits an event when a ModelRouter is updated
func (e *SystemEventEmitter) EmitModelRouterUpdated(router interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicModelRouterUpdated, "model_router", "updated", objectID, userID, router)
}

// EmitModelRouterDeleted emits an event when a ModelRouter is deleted
func (e *SystemEventEmitter) EmitModelRouterDeleted(objectID uint, userID uint) {
	e.EmitObjectEvent(TopicModelRouterDeleted, "model_router", "deleted", objectID, userID, nil)
}

// EmitSemanticRouterCreated emits an event when a SemanticRouter is created
func (e *SystemEventEmitter) EmitSemanticRouterCreated(router interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicSemanticRouterCreated, "semantic_router", "created", objectID, userID, router)
}

// EmitSemanticRouterUpdated emits an event when a SemanticRouter is updated
func (e *SystemEventEmitter) EmitSemanticRouterUpdated(router interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicSemanticRouterUpdated, "semantic_router", "updated", objectID, userID, router)
}

// EmitSemanticRouterDeleted emits an event when a SemanticRouter is deleted
func (e *SystemEventEmitter) EmitSemanticRouterDeleted(objectID uint, userID uint) {
	e.EmitObjectEvent(TopicSemanticRouterDeleted, "semantic_router", "deleted", objectID, userID, nil)
}

// EmitEmbedderCreated emits an event when an Embedder is created
func (e *SystemEventEmitter) EmitEmbedderCreated(embedder interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicEmbedderCreated, "embedder", "created", objectID, userID, embedder)
}

// EmitEmbedderUpdated emits an event when an Embedder is updated
func (e *SystemEventEmitter) EmitEmbedderUpdated(embedder interface{}, objectID uint, userID uint) {
	e.EmitObjectEvent(TopicEmbedderUpdated, "embedder", "updated", objectID, userID, embedder)
}

// EmitEmbedderDeleted emits an event when an Embedder is deleted
func (e *SystemEventEmitter) EmitEmbedderDeleted(objectID uint, userID uint) {
	e.EmitObjectEvent(TopicEmbedderDeleted, "embedder", "deleted", objectID, userID, nil)
}

// EmitSecretChanged emits a secret event (TopicSecretCreated, Updated or
// Deleted) without the secret itself.
func (e *SystemEventEmitter) EmitSecretChanged(topic, action string, objectID uint, userID uint) {
	e.EmitObjectEvent(topic, "secret", action, objectID, userID, nil)
}

// isNilPointer reports whether v is a typed nil pointer (a nil *models.LLM
// in an interface), whose promoted methods would panic.
func isNilPointer(v interface{}) bool {
	rv := reflect.ValueOf(v)
	return rv.Kind() == reflect.Ptr && rv.IsNil()
}
