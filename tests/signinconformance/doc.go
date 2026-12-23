// Package signinconformance signs real coding agents in to a real Studio and
// Microgateway (TAS-122). It is a release-gate check, not a CI test: it needs
// the agent's own binary (Codex: docker), tmux and an Enterprise license.
//
//	make test-signin-conformance
//
// It starts, as processes of its own with databases in a temporary folder:
// an Enterprise Studio (control plane), a hub-managed Microgateway (edge), a
// model vendor (a mock, or Anthropic or OpenAI itself) and one front that owns the
// host name the agent signs in to. The front routes by path alone, as an
// ingress must:
//
//	/x/{agent-type}/v1/*   to a Microgateway
//	/llm/*                 to a Microgateway (Codex's model calls)
//	everything else        to Studio
//
// The agent runs in a terminal of its own (tmux) with its own HOME, so it
// never sees the account or the settings of the user running the test.
//
// Codex runs in containers (codex.Dockerfile), because it reads the gateway
// from a machine-wide file and keeps its sign-in in the OS keyring.
//
// However a run ends, a timeout, Ctrl-C and kill -9 included, its processes are
// stopped and its temporary files removed. For that it needs Linux's /proc.
//
// Environment:
//
//	SIGNIN_STUDIO_BIN, SIGNIN_GATEWAY_BIN  Enterprise binaries (required; make builds them)
//	TYK_AI_LICENSE                         Enterprise license (required; never logged)
//	CLAUDE_BIN                             Claude Code (default: claude on the PATH)
//	SIGNIN_FRONT_IP                        address of the front (default 127.0.0.1, over http;
//	                                       any other address is served over https with a throwaway CA)
//	SIGNIN_FRONT_NAME                      host name for that address (default: the address)
//	SIGNIN_TYK_AI_BIN                      the tyk-ai helper, a static binary (Codex; make builds it)
//	SIGNIN_CODEX_VERSION                   Codex to install in the image (default: codexVersion)
//	SIGNIN_CODEX_IMAGE                     use this image instead of building one
//	SIGNIN_VENDOR=anthropic                Claude Code: call Anthropic (VT_ANTHROPIC_API_KEY,
//	                                       VT_ANTHROPIC_MODEL_LATEST); spends money
//	SIGNIN_VENDOR=openai                   Codex: call OpenAI (VT_OPENAI_API_KEY,
//	                                       VT_OPENAI_MODEL_LATEST); spends money
//	SIGNIN_BROWSER_NODE_PATH               approve in Chromium on Studio's own page: a node_modules with
//	                                       playwright; the Studio binary must be built with its UI
//	SIGNIN_KEEP_DIR                        keep logs, databases and screens here; also the agent's
//	                                       .credentials.json (its tokens) when a run ends without /logout,
//	                                       and the homes of the Codex containers
package signinconformance
