package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/aws/aws-sdk-go-v2/aws"
	v4signer "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sigV4VerifyHandler is a mock Bedrock endpoint that checks a request's SigV4
// signature the way AWS does: it rebuilds the request from the headers the
// Authorization header says were signed, as they arrived, and signs it
// again. A header changed after signing fails the check.
func sigV4VerifyHandler(accessKey, secret, region string, got *http.Header) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		*got = r.Header.Clone()
		body, _ := io.ReadAll(r.Body)
		auth := r.Header.Get("Authorization")
		signed := sigV4Between(auth, "SignedHeaders=", ",")
		want := sigV4Between(auth+",", "Signature=", ",")
		when, err := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
		if err != nil || signed == "" || want == "" {
			http.Error(w, "unsigned", http.StatusForbidden)
			return
		}
		check, _ := http.NewRequest(r.Method, "http://"+r.Host+r.URL.RequestURI(), bytes.NewReader(body))
		for _, h := range strings.Split(signed, ";") {
			if h != "host" {
				check.Header[http.CanonicalHeaderKey(h)] = r.Header.Values(h)
			}
		}
		sum := sha256.Sum256(body)
		err = v4signer.NewSigner().SignHTTP(context.Background(), aws.Credentials{AccessKeyID: accessKey, SecretAccessKey: secret},
			check, hex.EncodeToString(sum[:]), "bedrock", region, when)
		if err != nil || sigV4Between(check.Header.Get("Authorization")+",", "Signature=", ",") != want {
			http.Error(w, "signature mismatch", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"output":{"message":{"role":"assistant","content":[{"text":"ok"}]}},"stopReason":"end_turn","usage":{"inputTokens":1,"outputTokens":1,"totalTokens":2}}`))
	}
}

func sigV4Between(s, start, end string) string {
	i := strings.Index(s, start)
	if i < 0 {
		return ""
	}
	s = s[i+len(start):]
	if j := strings.Index(s, end); j >= 0 {
		return s[:j]
	}
	return s
}

// The /llm/rest/ Bedrock passthrough signs after httputil.ReverseProxy has
// changed the headers: a client's X-Forwarded-For (appended to) and
// Connection-listed headers (removed) used to break the signature, a 403
// from AWS.
func TestBedrockREST_SigV4SurvivesForwardedAndConnectionHeaders(t *testing.T) {
	t.Parallel()
	var received http.Header
	h := newFailoverHarness(t, sigV4VerifyHandler("AKIDTEST", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "us-east-1", &received), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.BEDROCK
		primary.Failover = models.LLMFailover{}
		primary.DefaultModel = "anthropic.claude-3"
		primary.Metadata = models.JSONMap{"aws_access_key_id": "AKIDTEST", "aws_secret_access_key": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "aws_region": "us-east-1"}
	})
	resp, body := h.post("/llm/rest/primary/model/anthropic.claude-3/converse",
		`{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`,
		"X-Forwarded-For", "203.0.113.7", "Connection", "X-Hop", "X-Hop", "drop-me")
	require.Equal(t, http.StatusOK, resp.StatusCode, "the SigV4 verifier rejected the request: %s", body)
	// The signature covers the headers as sent, without the Connection-listed
	// one. The caller's X-Forwarded-For is not forwarded at all (TAS-91,
	// C-L3), and the gateway adds none; were one added in transit, it is
	// left out of the signature (8xf.39).
	assert.Empty(t, received.Values("X-Forwarded-For"))
	assert.NotContains(t, sigV4Between(received.Get("Authorization"), "SignedHeaders=", ","), "x-forwarded-for")
	assert.Empty(t, received.Get("X-Hop"))
}

// awsFrontEnd is what AWS's front end does before it checks a signature: it
// appends the caller's address to X-Forwarded-For, and adds headers of its
// own.
func awsFrontEnd(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Front-End-Hop", "edge-1")
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			r.Header.Set("X-Forwarded-For", xff+",159.65.17.221")
		} else {
			r.Header.Set("X-Forwarded-For", "159.65.17.221")
		}
		next(w, r)
	}
}

// Real AWS rejected every non-streaming Bedrock call with 403
// SignatureDoesNotMatch (8xf.39): the gateway signed X-Forwarded-For (which
// ReverseProxy always sets) and AWS's front end appends to it before it
// checks. The forwarding headers are now left out of the signature, on
// /llm/rest/ and on the bridges, whose inner hop is /llm/rest/.
func TestBedrockREST_SigV4SurvivesAWSAppendingXForwardedFor(t *testing.T) {
	t.Parallel()
	var received http.Header
	h := newFailoverHarness(t, awsFrontEnd(sigV4VerifyHandler("AKIDTEST", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "us-east-1", &received)), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.BEDROCK
		primary.Failover = models.LLMFailover{}
		primary.DefaultModel = "anthropic.claude-3"
		primary.Metadata = models.JSONMap{"aws_access_key_id": "AKIDTEST", "aws_secret_access_key": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "aws_region": "us-east-1"}
	})
	converse := `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`
	for _, tc := range []struct {
		name, path, body string
		headers          []string
	}{
		{"llm rest", "/llm/rest/primary/model/anthropic.claude-3/converse", converse, nil},
		{"llm rest with a client XFF", "/llm/rest/primary/model/anthropic.claude-3/converse", converse, []string{"X-Forwarded-For", "203.0.113.7", "Forwarded", "for=203.0.113.7", "X-Real-IP", "203.0.113.7"}},
		{"ai bridge", "/ai/primary/v1/chat/completions", `{"model":"anthropic.claude-3","messages":[{"role":"user","content":"hi"}]}`, nil},
		{"anthropic bridge", "/anthropic/primary/v1/messages", `{"model":"claude","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`, []string{"x-api-key", h.apiKey}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := h.post(tc.path, tc.body, tc.headers...)
			require.Equal(t, http.StatusOK, resp.StatusCode, "the SigV4 verifier rejected the request: %s", body)
			assert.Contains(t, received.Get("X-Forwarded-For"), "159.65.17.221", "AWS appended to it")
			signed := sigV4Between(received.Get("Authorization"), "SignedHeaders=", ",")
			for _, h := range []string{"x-forwarded-for", "forwarded", "x-real-ip", "via"} {
				assert.NotContains(t, strings.Split(signed, ";"), h)
			}
			assert.Contains(t, signed, "host")
		})
	}
}
