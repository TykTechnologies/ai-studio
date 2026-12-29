// Package mdmpack turns the compiled settings of a coding agent into what an
// administrator rolls out to managed machines: a configuration profile for
// macOS, registry and Group Policy files for Windows, and root-owned files
// for Linux.
//
// Community Edition has only the stub. Enterprise Edition registers the
// builders via the factory in this package.
package mdmpack

import (
	"errors"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
)

// ErrEnterpriseFeature is returned by Community Edition for every pack.
var ErrEnterpriseFeature = errors.New("MDM packs are an Enterprise Edition feature - visit https://tyk.io/ai-studio/pricing for more information")

// ErrNothing: with this policy and delivery, no file goes on the machine.
var ErrNothing = errors.New("this policy puts nothing on the machine for this agent type and delivery")

// ErrSigning: a signing identity is configured and cannot be used.
var ErrSigning = errors.New("the configuration profile could not be signed; check MDM_SIGNING_CERT_PATH and MDM_SIGNING_KEY_PATH")

// Platform is the operating system a pack is for.
type Platform string

const (
	MacOS   Platform = "macos"
	Windows Platform = "windows"
	Linux   Platform = "linux"
)

// Platforms are all of them.
var Platforms = []Platform{MacOS, Windows, Linux}

// Input is a compiled version of a policy pack.
type Input struct {
	PackID  string
	Version string
	// Checksum is the version's, over the policy document.
	Checksum string
	// AgentType is the id in the agent type catalog, such as "claude_code".
	AgentType string
	Platform  Platform
	Delivery  emit.Delivery
	// StudioURL is this Studio, as the machines reach it.
	StudioURL string
	// Seed is the content of the file at toolrule.SeedPath, nil if the policy
	// has no rules for the hook.
	Seed []byte
	// Files are those of emit.Result. The builder takes the ones that go on
	// the machine.
	Files []emit.File
	// Warnings are the differences between the policy and what the agent does,
	// and NotEnforced those of them that the policy forbids and locks.
	Warnings    []emit.Warning
	NotEnforced []emit.Warning
}

// Pack is a zip archive for one agent type and platform.
type Pack struct {
	// Name is the file name.
	Name    string
	Content []byte
}

// Signing is the identity that signs configuration profiles: PEM files with
// the certificate, followed by its chain, and its private key. Without either
// path profiles are not signed; one that cannot be used is an error.
type Signing struct {
	CertPath string
	KeyPath  string
}

// Service builds packs.
type Service interface {
	Build(in Input) (*Pack, error)
}
