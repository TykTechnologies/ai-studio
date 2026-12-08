package models

import (
	"testing"
)

// The bodies the proxy writes for each kind of refusal.
const (
	testRequestBlockBody  = `{"error":"policy_violation","detail":"Policy error: Credentials in prompts (block) - Request blocked by policy"}`
	testResponseBlockBody = `{"filter_blocked":true,"block_reason":"Secrets in responses (block)","original_response":{}}`
	testBedrockBlockBody  = `{"error":{"message":"Policy error: Credentials in prompts (block) - Request blocked by policy"}}`
	testPlainBadRequest   = `{"error":{"message":"messages: field required","type":"invalid_request_error"}}`
)

// TestViolationDetails walks every rule of ViolationDetails, which the
// enterprise compliance service used to hold as extractViolationDetails.
func TestViolationDetails(t *testing.T) {
	tests := []struct {
		name                         string
		body                         string
		wantFilter, wantDetail, want string
	}{
		{"empty", "", "", "", ""},
		{"response filter block", testResponseBlockBody, "", "Secrets in responses (block)", ViolationFilterBlock},
		{"bedrock request block", testBedrockBlockBody, "", "Policy error: Credentials in prompts (block) - Request blocked by policy", ViolationFilterBlock},
		{"request filter block", testRequestBlockBody, "", "Policy error: Credentials in prompts (block) - Request blocked by policy", ViolationFilterBlock},
		{"named filter", `{"error":"policy_violation","detail":"Filter: pii_guard blocked this request"}`, "pii_guard", "Filter: pii_guard blocked this request", ViolationFilterBlock},
		{"filter in error", `{"error":"filter rejected","detail":"no"}`, "", "no", ViolationFilterBlock},
		{"Filter: prefix only", `{"error":"refused","detail":"Filter: x"}`, "x", "Filter: x", ViolationFilterBlock},
		{"budget in error", `{"error":"budget exceeded: monthly"}`, "", "budget exceeded: monthly", ViolationBudgetExceeded},
		{"budget in detail", `{"error":"limit","detail":"over budget"}`, "", "over budget", ViolationBudgetExceeded},
		{"Budget in detail", `{"error":"limit","detail":"Budget reached"}`, "", "Budget reached", ViolationBudgetExceeded},
		{"budget beats credential", `{"error":"credential budget"}`, "", "credential budget", ViolationBudgetExceeded},
		{"credential", `{"error":"credential_inactive","detail":"API credential is inactive"}`, "", "API credential is inactive", ViolationAuthFailure},
		{"auth", `{"error":"unauthorized app"}`, "", "unauthorized app", ViolationAuthFailure},
		{"model access", `{"error":"model access denied"}`, "", "model access denied", ViolationModelAccess},
		{"model with policy", `{"error":"model policy_violation"}`, "", "model policy_violation", ViolationFilterBlock},
		{"other error", `{"error":"app_inactive","detail":"app is inactive"}`, "", "app is inactive", ViolationPolicyViolation},
		{"error object, not a block", testPlainBadRequest, "", testPlainBadRequest, ""},
		{"not JSON, policy_violation", `blocked: policy_violation`, "", `blocked: policy_violation`, ViolationFilterBlock},
		{"not JSON, budget", `over budget`, "", `over budget`, ViolationBudgetExceeded},
		{"not JSON, credential", `bad credential`, "", `bad credential`, ViolationAuthFailure},
		{"not JSON, auth", `auth failed`, "", `auth failed`, ViolationAuthFailure},
		{"not JSON, other", `upstream exploded`, "", `upstream exploded`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filter, detail, typ := ViolationDetails(tt.body)
			if filter != tt.wantFilter || detail != tt.wantDetail || typ != tt.want {
				t.Errorf("ViolationDetails(%q) = (%q, %q, %q), want (%q, %q, %q)",
					tt.body, filter, detail, typ, tt.wantFilter, tt.wantDetail, tt.want)
			}
		})
	}
}

func TestClassifyBlock(t *testing.T) {
	tests := []struct {
		name        string
		code        int
		body        string
		wantBlocked bool
		wantType    string
	}{
		{"request filter block", 400, testRequestBlockBody, true, ViolationFilterBlock},
		{"response filter block", 400, testResponseBlockBody, true, ViolationFilterBlock},
		{"bedrock block", 400, testBedrockBlockBody, true, ViolationFilterBlock},
		{"403 budget", 403, `{"error":"budget exceeded: monthly"}`, true, ViolationBudgetExceeded},
		{"403 without a body", 403, "", true, ""},
		{"ordinary 400", 400, testPlainBadRequest, false, ""},
		{"400 without a body", 400, "", false, ""},
		{"block body on a success", 200, testRequestBlockBody, false, ""},
		{"401", 401, `{"error":"credential_inactive"}`, false, ""},
		{"5xx", 502, testRequestBlockBody, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			blocked, typ := ClassifyBlock(tt.code, tt.body)
			if blocked != tt.wantBlocked || typ != tt.wantType {
				t.Errorf("ClassifyBlock(%d, %q) = (%v, %q), want (%v, %q)", tt.code, tt.body, blocked, typ, tt.wantBlocked, tt.wantType)
			}
		})
	}
}

func TestMarkBlock(t *testing.T) {
	l := &ProxyLog{ResponseCode: 400, ResponseBody: testRequestBlockBody}
	l.MarkBlock()
	if l.Blocked == nil || !*l.Blocked || l.BlockType != ViolationFilterBlock {
		t.Fatalf("MarkBlock: blocked=%v type=%q", l.Blocked, l.BlockType)
	}
	// Set once: dropping the body afterwards (dont_log_bodies) and marking
	// again keeps the classification of the body the client was sent.
	l.ResponseBody = ""
	l.MarkBlock()
	if !*l.Blocked || l.BlockType != ViolationFilterBlock {
		t.Fatalf("MarkBlock after the body was dropped: blocked=%v type=%q", *l.Blocked, l.BlockType)
	}

	ok := &ProxyLog{ResponseCode: 200}
	ok.MarkBlock()
	if ok.Blocked == nil || *ok.Blocked {
		t.Fatalf("a success must be marked not blocked, got %v", ok.Blocked)
	}
	var none *ProxyLog
	none.MarkBlock() // no panic
}
