package proxy

import (
	"bytes"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// The vendor end-user field (models.LLM.VendorEndUserID, TAS-84 znqr.21)
// gives a vendor a stable pseudonym of who a request is for, for its abuse
// handling, without personal data:
//
//	k     = HKDF-SHA256(encryption key, info vendorEndUserLabel)
//	value = hex(HMAC-SHA256(k, input))
//
// The encryption key is MICROGATEWAY_ENCRYPTION_KEY on Studio and
// ENCRYPTION_KEY on a Microgateway, so the hub and its edges send the same
// value for the same person; rotating the key changes every value. The
// label is the construction's own, so the value never equals a credential
// hash or the agent tracing user.id pseudonym made from a related key.
// Only FIPS 140-3 approved primitives from the standard library are used.
const vendorEndUserLabel = "tyk-ai/vendor-end-user/v1"

// vendorEndUserMinKeyLen is the shortest key the hash is made with: 112
// bits, the least the Go Cryptographic Module allows for HKDF in FIPS mode.
const vendorEndUserMinKeyLen = 14

// endUserHasher makes vendor end-user values under one derived key.
type endUserHasher struct{ key []byte }

// newEndUserHasher returns the hasher for encryptionKey, or nil when the key
// is missing or too short: a node without a usable key sends no value.
func newEndUserHasher(encryptionKey string) *endUserHasher {
	if len(encryptionKey) < vendorEndUserMinKeyLen {
		return nil
	}
	k, err := hkdf.Key(sha256.New, []byte(encryptionKey), nil, vendorEndUserLabel, sha256.Size)
	if err != nil {
		return nil
	}
	return &endUserHasher{key: k}
}

// hash returns the value for input: 64 lower-case hexadecimal characters.
func (h *endUserHasher) hash(input string) string {
	mac := hmac.New(sha256.New, h.key)
	io.WriteString(mac, input)
	return hex.EncodeToString(mac.Sum(nil))
}

// What the input of the other kinds of end user starts with. The kinds are
// kept apart on purpose: user 5, agent App 5, client "5" and a "5" that an
// agent asserted are four end users, and a name an agent chose never shares a
// verified user's value. No issuer holds a NUL, so no other subject's input
// starts like this.
const (
	vendorEndUserAsserted = "asserted\x00"
	vendorEndUserActor    = "actor\x00"
	vendorEndUserClient   = "client\x00"
)

// vendorEndUserInput is what the value is made from: the subject
// ("iss|id"; vendorEndUserAsserted before it when it is asserted), else the
// actor (vendorEndUserActor and "iss|id"), else the OAuth client
// (vendorEndUserClient and its id); empty when the request has none of them
// (a shared App secret). A subject from an on-behalf-of hint counts only when
// the Agent may assert it: the value is not the caller's to choose. An auth
// plugin that names a Studio user's id without an issuer means that user.
func vendorEndUserInput(id *authidentity.Identity) string {
	if id == nil {
		return ""
	}
	subject := id.Subject
	if id.SubjectFromHint && !id.SubjectAsserted() {
		subject = nil
	}
	switch {
	case subject != nil && subject.ID != "" && id.SubjectAsserted():
		return vendorEndUserAsserted + subject.Issuer + "|" + subject.ID
	case subject != nil && subject.ID != "":
		return subject.Issuer + "|" + subject.ID
	case id.Actor != nil && id.Actor.ID != "":
		return vendorEndUserActor + id.Actor.Issuer + "|" + id.Actor.ID
	case id.Client != nil && id.Client.ID != "":
		return vendorEndUserClient + id.Client.ID
	}
	return ""
}

// vendorEndUserTarget reports which body field of llm's request to path
// carries the end user: OpenAI chat completions and responses take
// safety_identifier, Anthropic messages take metadata.user_id. Other vendors
// and operations have none.
func vendorEndUserTarget(llm *models.LLM, r *http.Request) (openAI, anthropic bool) {
	if llm == nil || !llm.VendorEndUserID || r.Method != http.MethodPost {
		return false, false
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	switch llm.Vendor {
	case models.OPENAI:
		return strings.HasSuffix(path, "/chat/completions") || strings.HasSuffix(path, "/responses"), false
	case models.ANTHROPIC:
		return false, strings.HasSuffix(path, "/messages")
	}
	return false, false
}

// setVendorEndUser writes the vendor end-user field of r's body when llm
// has the setting on. The gateway owns the field then: a value the client
// sent is replaced, and removed when there is no value to send (no subject,
// actor or client, or no usable key). With the setting off, for other
// vendors and operations, and for a body that is not a JSON object, the
// body is left as it is. It returns the body r now carries, the one the
// vendor gets, or nil when it did not read the body.
func (p *Proxy) setVendorEndUser(r *http.Request, llm *models.LLM) ([]byte, error) {
	openAI, anthropic := vendorEndUserTarget(llm, r)
	if !openAI && !anthropic {
		return nil, nil
	}
	if r.Body == nil || r.Body == http.NoBody {
		return nil, nil
	}
	body, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if err != nil {
		return nil, err
	}
	out, ok := withVendorEndUser(body, p.vendorEndUserValue(r), anthropic)
	if !ok {
		out = body
	}
	r.Body = io.NopCloser(bytes.NewReader(out))
	r.ContentLength = int64(len(out))
	r.Header.Set("Content-Length", strconv.Itoa(len(out)))
	return out, nil
}

// vendorEndUserValue is the value for r's identity, or "" when there is
// none to send.
func (p *Proxy) vendorEndUserValue(r *http.Request) string {
	if p.endUser == nil {
		return ""
	}
	in := vendorEndUserInput(AuthIdentityFromContext(r.Context()))
	if in == "" {
		return ""
	}
	return p.endUser.hash(in)
}

// withVendorEndUser returns body with the end-user field set to value, or
// removed when value is empty; false when body is not a JSON object.
func withVendorEndUser(body []byte, value string, anthropic bool) ([]byte, bool) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return nil, false
	}
	if !anthropic {
		setOrDelete(obj, "safety_identifier", value)
		return encodeBody(obj)
	}
	var meta map[string]json.RawMessage
	if raw, ok := obj["metadata"]; ok {
		_ = json.Unmarshal(raw, &meta) // not an object: replaced
	}
	if meta == nil {
		meta = map[string]json.RawMessage{}
	}
	setOrDelete(meta, "user_id", value)
	if len(meta) == 0 {
		delete(obj, "metadata")
	} else {
		raw, ok := encodeBody(meta)
		if !ok {
			return nil, false
		}
		obj["metadata"] = bytes.TrimSpace(raw)
	}
	return encodeBody(obj)
}

func setOrDelete(obj map[string]json.RawMessage, key, value string) {
	if value == "" {
		delete(obj, key)
		return
	}
	b, _ := json.Marshal(value)
	obj[key] = b
}

// encodeBody encodes obj without HTML escaping, so the rest of the body
// (prompts with <, > or &) goes to the vendor as the client wrote it.
func encodeBody(obj map[string]json.RawMessage) ([]byte, bool) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(obj); err != nil {
		return nil, false
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), true
}
