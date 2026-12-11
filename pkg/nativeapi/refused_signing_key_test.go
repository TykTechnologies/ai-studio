package nativeapi

import (
	"errors"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/secrets"
)

// A signing secret or vendor credential that does not decrypt (key unset or
// changed) never signs: the vendor-credential fallback is not taken, and the
// public RefusedCredential marker is no key, so IDs cannot be forged with it.
func TestUnreadableSigningKeysNeverSign(t *testing.T) {
	secrets.UseMinScryptCostForTests()
	t.Setenv("TYK_AI_SECRET_KEY", "signing-key-a")
	storedSecret := secrets.MustEncryptValue(t, "hub-generated-signing-secret")
	llm := llmWithKeys("sk-vendor", storedSecret, "", nil)
	mustLLMCodec(t, llm, time.Now())

	t.Setenv("TYK_AI_SECRET_KEY", "signing-key-b")
	if !llm.ResourceSigningSecretUnreadable() {
		t.Fatal("a secret stored under another key must read as unreadable")
	}
	if _, err := CodecForLLM(llm, time.Now()); !errors.Is(err, ErrEmptyKey) {
		t.Fatalf("CodecForLLM with an unreadable signing secret: err = %v, want ErrEmptyKey", err)
	}

	if _, err := CredentialKey(secrets.RefusedCredential); err == nil {
		t.Fatal("CredentialKey(RefusedCredential) must fail")
	}
	if _, err := NewCodec(secrets.RefusedCredential); err == nil {
		t.Fatal("NewCodec(RefusedCredential) must fail")
	}

	// No signing secret at all is still the vendor-credential codec.
	if (llmWithKeys("sk-vendor", "", "", nil)).ResourceSigningSecretUnreadable() {
		t.Fatal("an LLM without a signing secret is not unreadable")
	}
	mustLLMCodec(t, llmWithKeys("sk-vendor", "", "", nil), time.Now())
}
