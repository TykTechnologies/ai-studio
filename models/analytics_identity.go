package models

import (
	"encoding/json"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// AnalyticsIdentity holds the identity contract's section 9 fields on an
// analytics record (ProxyLog, LLMChatRecord, ToolCallRecord, and the edge's
// analytics event), next to the record's on_behalf_of and acting_agent,
// which keep their meaning (TAS-84 D2). It is embedded, so its columns sit
// on each table. Every column is nullable: older rows, and rows written
// without an identity context, read as having none.
//
// IdentityUserID is the contract's user_id: the Studio user the subject
// resolved to (R12), or the owner of a personal key or OAuth token. The
// record's own user_id column stays the App owner; the two differ when an
// agent App or a project App carries a resolved human subject. Exports and
// the analytics filters name it user_id (IdentityExport).
//
// The fields carry no gorm indexes: llm_chat_records, which the identity
// usage report reads, gets its agent_id and identity_user_id indexes from
// ConcurrentIndexes (built without blocking writes on a large table). An
// index on another table is added with the first query that needs it.
//
// It never holds a token, a key or a raw jti.
type AnalyticsIdentity struct {
	OnBehalfOfIssuer    string `gorm:"size:255"`
	SubjectVerification string `gorm:"size:16"`
	ActingAgentIssuer   string `gorm:"size:255"`
	ClientID            string `gorm:"size:255"`
	// AgentID is the resolved Agent: the id of the App of kind agent; NULL
	// for any other App.
	AgentID        *uint
	IdentityUserID *uint
	// DelegationMode, Assurance and DelegationDepth are derived from the
	// identity context (never read from a claim).
	DelegationMode            string `gorm:"size:16"`
	Assurance                 string `gorm:"size:16"`
	CredentialType            string `gorm:"size:16"`
	DelegationDepth           *int
	AgentTypeID               string `gorm:"size:255"`
	AgentTypeVersion          string `gorm:"size:255"`
	AgentTypeSource           string `gorm:"size:16"`
	ManagedPolicyID           string `gorm:"size:255"`
	ManagedPolicyVersion      string `gorm:"size:255"`
	ManagedPolicyVerification string `gorm:"size:16"`
	SessionID                 string `gorm:"size:255"`
	IdentityContractVersion   string `gorm:"size:8"`
	// PriorActors are the actors before acting_agent in a nested act chain,
	// most recent first, as a JSON array of iss and id
	// (IdentityContext.PriorActorsJSON); NULL when there are none.
	// Information only: never a policy input (contract R11), and no filter
	// or group-by reads it.
	PriorActors *string `gorm:"type:text"`
}

// identityEnumSize is the width of the short identity columns (verification,
// assurance, credential type, delegation mode, agent type source).
const identityEnumSize = 16

// NewAnalyticsIdentity is the section 9 fields of ic, each cut to its column
// (an issuer, id or session id by BoundTraceIdentity; edge values are
// untrusted). It is empty for nil. An agent id that is not an App id is
// dropped rather than stored as something it is not.
func NewAnalyticsIdentity(ic *authidentity.IdentityContext) AnalyticsIdentity {
	if ic == nil {
		return AnalyticsIdentity{}
	}
	depth := ic.DelegationDepth()
	f := AnalyticsIdentity{
		SubjectVerification:     clampString(string(authidentity.VerificationNone), identityEnumSize),
		DelegationMode:          clampString(string(ic.DelegationMode()), identityEnumSize),
		Assurance:               clampString(string(ic.Assurance()), identityEnumSize),
		CredentialType:          clampString(string(ic.CredentialType), identityEnumSize),
		DelegationDepth:         &depth,
		SessionID:               BoundTraceIdentity(ic.SessionID),
		IdentityContractVersion: authidentity.ContractVersion,
	}
	if s := ic.Subject; s != nil && s.ID != "" {
		f.OnBehalfOfIssuer = BoundTraceIdentity(s.Issuer)
		f.SubjectVerification = clampString(string(s.Verification), identityEnumSize)
		if f.SubjectVerification == "" {
			f.SubjectVerification = string(authidentity.VerificationNone)
		}
	}
	// acting_agent is the actor, else the client (R4): its issuer follows
	// the same choice; a client carries none.
	if a := ic.Actor; a != nil && a.ID != "" {
		f.ActingAgentIssuer = BoundTraceIdentity(a.Issuer)
	}
	if c := ic.Client; c != nil {
		f.ClientID = BoundTraceIdentity(c.ID)
	}
	if n, err := strconv.ParseUint(ic.AgentID, 10, 32); err == nil && n != 0 {
		id := uint(n)
		f.AgentID = &id
	}
	if ic.UserID != 0 {
		uid := ic.UserID
		f.IdentityUserID = &uid
	}
	if t := ic.AgentType; t != nil && t.ID != "" {
		f.AgentTypeID = BoundTraceIdentity(t.ID)
		f.AgentTypeVersion = BoundTraceIdentity(t.Version)
		f.AgentTypeSource = clampString(string(t.Source), identityEnumSize)
	}
	if m := ic.ManagedPolicy; m != nil && m.ID != "" {
		f.ManagedPolicyID = BoundTraceIdentity(m.ID)
		f.ManagedPolicyVersion = BoundTraceIdentity(m.Version)
		f.ManagedPolicyVerification = clampString(string(m.Verification), identityEnumSize)
	}
	if prior := ic.PriorActorsJSON(); prior != "" {
		f.PriorActors = &prior
	}
	return f
}

// policyChecksumSize is the width of llm_chat_records.managed_policy_checksum.
const policyChecksumSize = 128

// BoundPolicyChecksum is a declared or edge-reported policy checksum as it is
// stored.
func BoundPolicyChecksum(s string) string {
	return clampString(BoundTraceIdentity(s), policyChecksumSize)
}

// Context is an identity context with f's fields, for usage recorded without
// a request in flight (a settled batch) that goes to the hub, which derives
// the fields again: NewAnalyticsIdentity of it is f. onBehalfOf and actingAgent
// are the record's columns of those names. Nil when f was never recorded.
// What f does not hold is absent: an actor's verification. Prior actors that
// f only counts (over authidentity.MaxPriorActors, or f is from before
// PriorActors) are "unknown".
func (f *AnalyticsIdentity) Context(onBehalfOf, actingAgent string, appID uint) *authidentity.IdentityContext {
	if !f.Recorded() {
		return nil
	}
	ic := &authidentity.IdentityContext{
		AppID:          appID,
		CredentialType: authidentity.CredentialType(f.CredentialType),
		SessionID:      f.SessionID,
	}
	if onBehalfOf != "" {
		ic.Subject = &authidentity.Principal{Issuer: f.OnBehalfOfIssuer, ID: onBehalfOf, Verification: authidentity.Verification(f.SubjectVerification)}
	}
	// Without an actor, acting_agent is the client (R4) and the depth is 0.
	if f.DelegationDepth != nil && *f.DelegationDepth > 0 && actingAgent != "" {
		ic.Actor = &authidentity.Principal{Issuer: f.ActingAgentIssuer, ID: actingAgent, Verification: authidentity.VerificationNone}
		prior := f.priorActors()
		for i := range *f.DelegationDepth - 1 {
			p := authidentity.Principal{ID: "unknown"}
			if i < len(prior) {
				p.Issuer, p.ID = prior[i].Issuer, prior[i].ID
			}
			ic.PriorActors = append(ic.PriorActors, p)
		}
	}
	if f.ClientID != "" {
		ic.Client = &authidentity.Client{ID: f.ClientID}
	}
	if f.AgentID != nil {
		ic.AgentID = strconv.FormatUint(uint64(*f.AgentID), 10)
	}
	if f.IdentityUserID != nil {
		ic.UserID = *f.IdentityUserID
	}
	if f.AgentTypeID != "" {
		ic.AgentType = &authidentity.AgentType{ID: f.AgentTypeID, Version: f.AgentTypeVersion, Source: authidentity.AgentTypeSource(f.AgentTypeSource)}
	}
	if f.ManagedPolicyID != "" {
		ic.ManagedPolicy = &authidentity.ManagedPolicy{ID: f.ManagedPolicyID, Version: f.ManagedPolicyVersion,
			Verification: authidentity.Verification(f.ManagedPolicyVerification)}
	}
	return ic
}

// Recorded reports whether the fields were written from an identity
// context (identity_contract_version is set on every such row).
func (f *AnalyticsIdentity) Recorded() bool {
	return f != nil && f.IdentityContractVersion != ""
}

// IdentityExport is a record's section 9 identity in the contract's field
// names, for API responses: the identity object. UserID is
// identity_user_id (the record's own user_id is the App owner).
type IdentityExport struct {
	OnBehalfOf                string `json:"on_behalf_of,omitempty"`
	OnBehalfOfIssuer          string `json:"on_behalf_of_issuer,omitempty"`
	SubjectVerification       string `json:"subject_verification,omitempty"`
	ActingAgent               string `json:"acting_agent,omitempty"`
	ActingAgentIssuer         string `json:"acting_agent_issuer,omitempty"`
	ClientID                  string `json:"client_id,omitempty"`
	AgentID                   string `json:"agent_id,omitempty"`
	AppID                     string `json:"app_id,omitempty"`
	UserID                    string `json:"user_id,omitempty"`
	DelegationMode            string `json:"delegation_mode,omitempty"`
	Assurance                 string `json:"assurance,omitempty"`
	CredentialType            string `json:"credential_type,omitempty"`
	DelegationDepth           *int   `json:"delegation_depth,omitempty"`
	AgentTypeID               string `json:"agent_type_id,omitempty"`
	AgentTypeVersion          string `json:"agent_type_version,omitempty"`
	AgentTypeSource           string `json:"agent_type_source,omitempty"`
	ManagedPolicyID           string `json:"managed_policy_id,omitempty"`
	ManagedPolicyVersion      string `json:"managed_policy_version,omitempty"`
	ManagedPolicyVerification string `json:"managed_policy_verification,omitempty"`
	// ManagedPolicyChecksum is set on proxy logs only, from the chat record.
	ManagedPolicyChecksum   string `json:"managed_policy_checksum,omitempty"`
	SessionID               string `json:"session_id,omitempty"`
	IdentityContractVersion string `json:"identity_contract_version"`
	// PriorActors are the actors before acting_agent in a delegation chain,
	// most recent first. Information only: no policy reads them.
	PriorActors []authidentity.PriorActor `json:"prior_actors,omitempty"`
}

// Export is the identity object of a record with these fields and its
// on_behalf_of, acting_agent and App; nil for a record written without an
// identity context.
func (f *AnalyticsIdentity) Export(onBehalfOf, actingAgent string, appID uint) *IdentityExport {
	if !f.Recorded() {
		return nil
	}
	return &IdentityExport{
		OnBehalfOf:                onBehalfOf,
		OnBehalfOfIssuer:          f.OnBehalfOfIssuer,
		SubjectVerification:       f.SubjectVerification,
		ActingAgent:               actingAgent,
		ActingAgentIssuer:         f.ActingAgentIssuer,
		ClientID:                  f.ClientID,
		AgentID:                   uintPtrString(f.AgentID),
		AppID:                     uintString(appID),
		UserID:                    uintPtrString(f.IdentityUserID),
		DelegationMode:            f.DelegationMode,
		Assurance:                 f.Assurance,
		CredentialType:            f.CredentialType,
		DelegationDepth:           f.DelegationDepth,
		AgentTypeID:               f.AgentTypeID,
		AgentTypeVersion:          f.AgentTypeVersion,
		AgentTypeSource:           f.AgentTypeSource,
		ManagedPolicyID:           f.ManagedPolicyID,
		ManagedPolicyVersion:      f.ManagedPolicyVersion,
		ManagedPolicyVerification: f.ManagedPolicyVerification,
		SessionID:                 f.SessionID,
		IdentityContractVersion:   f.IdentityContractVersion,
		PriorActors:               f.priorActors(),
	}
}

// priorActors reads the stored prior actors. A value that is not what
// NewAnalyticsIdentity writes is left out and logged: it never fails the
// record it is on.
func (f *AnalyticsIdentity) priorActors() []authidentity.PriorActor {
	if f.PriorActors == nil || *f.PriorActors == "" {
		return nil
	}
	var out []authidentity.PriorActor
	if err := json.Unmarshal([]byte(*f.PriorActors), &out); err != nil {
		logger.Warnf("Analytics record: the stored prior actors cannot be read and are left out: %v", err)
		return nil
	}
	return out
}

func uintPtrString(p *uint) string {
	if p == nil {
		return ""
	}
	return uintString(*p)
}

func uintString(n uint) string {
	if n == 0 {
		return ""
	}
	return strconv.FormatUint(uint64(n), 10)
}
