package oauthcimd

import (
	"encoding/json"
	"fmt"
)

// keyMaterial are the members that make a public key (RFC 7638), for every
// key type. A key whose other members changed, its kid for example, is still
// the same key. It is decoded like the verifier decodes keys, so both read
// the same key from the same JSON.
type keyMaterial struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	N   string `json:"n"`
	E   string `json:"e"`
}

// KeepPublishedKeys returns the keys of stored, a JWK set, that published
// still holds, as a JWK set, and how many it left out. It never adds a key:
// one that is only in published is new, and counts once an authorization
// stores the document. An empty published holds no keys.
func KeepPublishedKeys(stored, published json.RawMessage) (kept json.RawMessage, removed int, err error) {
	have, err := keysOf(stored)
	if err != nil {
		return nil, 0, err
	}
	now, err := keysOf(published)
	if err != nil {
		return nil, 0, err
	}
	still := map[keyMaterial]bool{}
	for _, k := range now {
		id, err := materialOf(k)
		if err != nil {
			return nil, 0, err
		}
		still[id] = true
	}
	keep := []json.RawMessage{}
	for _, k := range have {
		id, err := materialOf(k)
		if err != nil {
			return nil, 0, err
		}
		if still[id] {
			keep = append(keep, k)
		}
	}
	if len(keep) == len(have) {
		return stored, 0, nil
	}
	kept, err = json.Marshal(map[string][]json.RawMessage{"keys": keep})
	return kept, len(have) - len(keep), err
}

func keysOf(jwks json.RawMessage) ([]json.RawMessage, error) {
	if len(jwks) == 0 {
		return nil, nil
	}
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.Unmarshal(jwks, &set); err != nil {
		return nil, fmt.Errorf("%w: jwks must be a JWK set", ErrInvalidDocument)
	}
	return set.Keys, nil
}

func materialOf(key json.RawMessage) (keyMaterial, error) {
	var m keyMaterial
	if err := json.Unmarshal(key, &m); err != nil {
		return m, fmt.Errorf("%w: a key of the jwks cannot be read", ErrInvalidDocument)
	}
	return m, nil
}
