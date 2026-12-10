import { getConfig } from "../../../config";
import { generateSlug } from "../../../admin/components/wizards/quick-start/utils";

// Quick-start snippets for a project key or a personal key. The key itself
// is never written into a snippet: snippets read it from an environment
// variable, so a snippet can be copied, pasted or screenshotted without
// carrying the secret.

export const KEY_ENV = "TYK_AI_KEY";

// The gateway's base URL, as the App pages compute it.
export const gatewayBaseUrl = () => {
  const config = getConfig() || {};
  return (
    config.proxyURL ||
    `${window.location.protocol}//${window.location.hostname}:9090`
  ).replace(/\/+$/, "");
};

// The project's model providers, by slug (the name the gateway routes on).
// An asset deleted since it was added has no name and is left out.
export const llmSlugs = (assets = []) =>
  assets
    .filter((a) => a.type === "llm" && a.name)
    .map((a) => ({ id: a.id, name: a.name, slug: generateSlug(a.name) }))
    .filter((l) => l.slug);

// The OpenAI-compatible endpoint of one model provider.
export const openAIBaseUrl = (base, slug) => `${base}/ai/${slug}/v1`;

// The vendor-native endpoint of one model provider (the Anthropic SDK's
// base URL when the provider is Anthropic).
export const nativeBaseUrl = (base, slug) => `${base}/llm/call/${slug}`;

const pyHeaders = (budgetCode) =>
  budgetCode ? `,\n    default_headers={"X-Tyk-Project": "${budgetCode}"}` : "";

// openAISnippet: Python, OpenAI SDK. With budgetCode (a personal key), the
// request names its project with X-Tyk-Project.
export const openAISnippet = (base, slug, budgetCode) =>
  `import os
from openai import OpenAI

client = OpenAI(
    base_url="${openAIBaseUrl(base, slug)}",
    api_key=os.environ["${KEY_ENV}"]${pyHeaders(budgetCode)},
)
reply = client.chat.completions.create(
    model="<model>",
    messages=[{"role": "user", "content": "Hello"}],
)
print(reply.choices[0].message.content)`;

// anthropicSnippet: Python, Anthropic SDK, for an Anthropic model provider.
export const anthropicSnippet = (base, slug, budgetCode) =>
  `import os
import anthropic

client = anthropic.Anthropic(
    base_url="${nativeBaseUrl(base, slug)}",
    api_key=os.environ["${KEY_ENV}"]${pyHeaders(budgetCode)},
)
message = client.messages.create(
    model="<model>",
    max_tokens=256,
    messages=[{"role": "user", "content": "Hello"}],
)
print(message.content[0].text)`;

// curlSnippet: the same request with curl.
export const curlSnippet = (base, slug, budgetCode) =>
  [
    `curl ${openAIBaseUrl(base, slug)}/chat/completions \\`,
    `  -H "Authorization: Bearer $${KEY_ENV}" \\`,
    ...(budgetCode ? [`  -H "X-Tyk-Project: ${budgetCode}" \\`] : []),
    `  -H "Content-Type: application/json" \\`,
    `  -d '{"model": "<model>", "messages": [{"role": "user", "content": "Hello"}]}'`,
  ].join("\n");
