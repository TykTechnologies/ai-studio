#!/usr/bin/env python3
"""Reference implementation of the context ledger's fp_version 1.

It is written from the specification in pkg/contextledger/fingerprint.go and
shares no code with the gateway, so the vectors it writes test the Go code
against something other than itself. It favours clarity over speed.

    python3 reference.py            rewrite vectors.json from cases.json
    python3 reference.py --check    fail if vectors.json is out of date
"""
import hashlib
import hmac
import json
import pathlib
import re
import sys

SHORT = {'"': '\\"', "\\": "\\\\", "\b": "\\b", "\f": "\\f", "\n": "\\n", "\r": "\\r", "\t": "\\t"}
MARKERS = ("cache_control", "prompt_cache_breakpoint")
IGNORED = ("id", "tool_use_id", "call_id", "tool_call_id", "status", "caller", "annotations", "logprobs", "phase")
TEXT = ("text", "input_text", "output_text")
BILLING = "x-anthropic-billing-header:"
ROLES = {"system": "system", "developer": "developer", "assistant": "assistant", "model": "assistant"}
SETTINGS = {
    "anthropic": ["tool_choice", "thinking", "output_config", "speed", "context_management"],
    "openai": ["tool_choice", "parallel_tool_calls", "reasoning_effort", "verbosity", "response_format", "prompt_cache_options"],
    "openai_responses": ["tool_choice", "parallel_tool_calls", "reasoning", "text", "context_management", "prompt_cache_options"],
    "google_ai": ["toolConfig", "tool_config", "cachedContent", "cached_content", "generationConfig.thinkingConfig",
                  "generation_config.thinking_config", "generationConfig.responseSchema", "generationConfig.responseMimeType"],
}


class Number(str):
    """A JSON number, kept as it was written."""


def parse(text):
    return json.loads(text, parse_int=Number, parse_float=Number, parse_constant=Number)


def valid(s):
    return "".join("\ufffd" if 0xD800 <= ord(c) < 0xE000 else c for c in s)


def quote(s):
    return '"' + "".join(SHORT.get(c) or ("\\u%04x" % ord(c) if c < " " else c) for c in valid(s)) + '"'


def encode(v, ordered=False):
    """Canonical JSON; ordered keeps the members in the order they were sent."""
    if v is None:
        return "null"
    if v is True or v is False:
        return "true" if v else "false"
    if isinstance(v, Number):
        return str(v)
    if isinstance(v, str):
        return quote(v)
    if isinstance(v, list):
        return "[" + ",".join(encode(e, ordered) for e in v) + "]"
    items = [(valid(k), e) for k, e in v.items()]
    if not ordered:
        items.sort(key=lambda kv: kv[0].encode())
    return "{" + ",".join(quote(k) + ":" + encode(e, ordered) for k, e in items) + "}"


def unmarked(v):
    """v without cache markers, at any depth."""
    if isinstance(v, dict):
        return {k: unmarked(e) for k, e in v.items() if k not in MARKERS}
    if isinstance(v, list):
        return [unmarked(e) for e in v]
    return v


def clean(v):
    return {k: e for k, e in v.items() if k not in IGNORED} if isinstance(v, dict) else v


def text(v):
    return v if isinstance(v, str) and not isinstance(v, Number) else ""


def listed(v):
    """Google accepts a lone object where it documents a list."""
    return v if isinstance(v, list) else [v] if isinstance(v, dict) else []


def content(v):
    """The body of a tool result."""
    v = unmarked(v)
    if v is None:
        return ""
    if isinstance(v, str) and not isinstance(v, Number):
        return v
    if isinstance(v, list):
        if len(v) == 1 and isinstance(v[0], dict) and v[0].get("type") in TEXT:
            return text(v[0].get("text"))
        return encode([clean(e) for e in v])
    return encode(v)


def ttl(marker):
    m = re.fullmatch(r"(\d+)([smh])", text(marker.get("ttl")) if isinstance(marker, dict) else "")
    return int(m[1]) * {"s": 1, "m": 60, "h": 3600}[m[2]] if m else 0


def markers_in(v):
    if isinstance(v, dict):
        for k, e in v.items():
            if k in MARKERS:
                if e is not None:
                    yield ttl(e)
            else:
                yield from markers_in(e)
    elif isinstance(v, list):
        for e in v:
            yield from markers_in(e)


class Request:
    def __init__(self, fmt, body):
        self.fmt, self.q = fmt, parse(body)
        self.static, self.messages, self.raw, self.markers = [], [], [], []
        self.leading = True
        self.top()
        getattr(self, fmt)()

    def add(self, static, kind, role, name, body, src):
        if kind == "text" and body == "":
            return
        blocks, part = (self.static, "static") if static else (self.messages, "messages")
        for t in markers_in(src):
            self.markers.append({"part": part, "block": len(blocks), "ttl_seconds": t})
        blocks.append({"kind": kind, "role": role, "name": valid(name), "body": valid(body)})
        if static and kind != "client_meta":
            self.raw.append((kind, role, encode(unmarked(src), True)))

    def top(self):
        """Markers on the request itself: automatic (moving) breakpoints."""
        if self.fmt == "anthropic" and self.q.get("cache_control") is not None:
            self.markers.append({"part": "request", "block": 0, "ttl_seconds": ttl(self.q["cache_control"])})

    # tools

    def tool(self, t, role="", prefix="", static=True):
        if not isinstance(t, dict):
            return self.add(static, "tool_def", role, prefix, encode(unmarked(t)), t)
        inner = next((t[k] for k in ("function", "custom") if isinstance(t.get(k), dict)), t)
        name = prefix + (text(inner.get("name")) or text(t.get("type")))
        if t.get("type") == "namespace" and isinstance(t.get("tools"), list):
            own = {k: v for k, v in t.items() if k != "tools"}
            self.add(static, "tool_def", role, name, encode(unmarked(own)), own)
            for e in t["tools"]:
                self.tool(e, role, name + "/", static)
            return
        self.add(static, "tool_def", role, name, encode(unmarked(t)), t)

    def tools(self, ts, role="", static=True):
        for t in ts if isinstance(ts, list) else []:
            self.tool(t, role, "", static)

    # content

    def parts(self, role, c):
        """The blocks of a message's content; system parts at the front are static."""
        if isinstance(c, str) and not isinstance(c, Number):
            c = [{"type": "text", "text": c}]
        for p in c if isinstance(c, list) else []:
            self.part(role, p)

    def is_static(self, role):
        self.leading = self.leading and role in ("system", "developer")
        return self.leading

    def part(self, role, p):
        static = self.is_static(role)
        if not isinstance(p, dict):
            return self.add(static, "other", role, "", encode(p), p)
        t = text(p.get("type"))
        add = lambda kind, name, body: self.add(static, kind, role, name, body, p)
        name = text(p.get("name"))
        if text(p.get("namespace")):
            name = p["namespace"] + "/" + name
        if t in TEXT:
            body = text(p.get("text"))
            meta = static and self.fmt == "anthropic" and body.startswith(BILLING) and "\n" not in body
            add("client_meta" if meta else "text", "", body)
        elif t in ("tool_use", "server_tool_use", "mcp_tool_use"):
            add("tool_call", name, encode(unmarked(p.get("input"))))
        elif t == "function_call":
            add("tool_call", name, text(p.get("arguments")))
        elif t == "custom_tool_call":
            add("tool_call", name, text(p.get("input")))
        elif t == "tool_search_call":
            add("tool_call", "tool_search", encode(unmarked(p.get("arguments"))))
        elif t == "tool_search_output":
            add("tool_result", "", encode(unmarked(p.get("tools"))))
        elif t == "tool_result" or t.endswith("_tool_result"):
            add("tool_result", "", content(p.get("content")))
        elif t.endswith("_output"):
            add("tool_result", "", content(p.get("output")))
        elif t in ("thinking", "redacted_thinking", "reasoning"):
            sealed = next((p[k] for k in ("signature", "data", "encrypted_content") if text(p.get(k))), None)
            rest = {k: v for k, v in clean(unmarked(p)).items() if k != "type"}
            add("reasoning", "", sealed if sealed is not None else encode(rest))
        else:
            add("other", t, encode(clean(unmarked(p))))

    # formats

    def anthropic(self):
        self.tools(self.q.get("tools"))
        self.parts("system", self.q.get("system"))
        self.leading = False
        for m in self.q.get("messages") or []:
            self.parts(ROLES.get(text(m.get("role")), "user"), m.get("content"))

    def openai(self):
        self.tools(self.q.get("tools"))
        for f in self.q.get("functions") or []:
            self.tool(f)
        for m in self.q.get("messages") or []:
            wire = text(m.get("role"))
            role = ROLES.get(wire, "user")
            if wire in ("tool", "function"):
                self.leading = False
                self.add(False, "tool_result", role, "", content(m.get("content")), m)
                continue
            if text(m.get("reasoning_content")):
                self.leading = False
                self.add(False, "reasoning", role, "", m["reasoning_content"], None)
            self.parts(role, m.get("content"))
            calls = list(m.get("tool_calls") or [])
            if isinstance(m.get("function_call"), dict):
                calls.append({"function": m["function_call"]})
            for c in calls:
                self.leading = False
                f = next((c[k] for k in ("function", "custom") if isinstance(c.get(k), dict)), {})
                self.add(False, "tool_call", role, text(f.get("name")), text(f.get("arguments")) or text(f.get("input")), c)

    def openai_responses(self):
        self.tools(self.q.get("tools"))
        self.parts("system", self.q.get("instructions"))
        items = self.q.get("input")
        if isinstance(items, str):
            items = [{"role": "user", "content": items}]
        for i in items or []:
            t, role = text(i.get("type")), ROLES.get(text(i.get("role")), "user")
            if t == "additional_tools":
                self.tools(i.get("tools"), role, self.leading)
            elif t in ("", "message"):
                self.parts(role, i.get("content"))
            else:
                self.part("user" if t.endswith("_output") else "assistant", i)

    def google_ai(self):
        for t in listed(self.q.get("tools")):
            for k, v in t.items():
                if k in ("functionDeclarations", "function_declarations"):
                    self.tools(v)
                else:
                    self.add(True, "tool_def", "", k, encode(v), {k: v})
        system = self.q.get("systemInstruction", self.q.get("system_instruction"))
        if isinstance(system, dict):
            self.google_parts("system", system.get("parts"))
        self.leading = False
        for m in listed(self.q.get("contents")):
            self.google_parts(ROLES.get(text(m.get("role")), "user"), m.get("parts"))

    def google_parts(self, role, ps):
        for p in listed(ps):
            get = lambda camel, snake: p.get(camel, p.get(snake))
            call, result = get("functionCall", "function_call"), get("functionResponse", "function_response")
            static = self.is_static(role)
            if isinstance(call, dict):
                self.add(static, "tool_call", role, text(call.get("name")), encode(call.get("args")), p)
            elif isinstance(result, dict):
                self.add(static, "tool_result", role, text(result.get("name")), encode(result.get("response")), p)
            elif isinstance(p.get("text"), str):
                self.add(static, "reasoning" if p.get("thought") is True else "text", role, "", p["text"], p)
            else:
                rest = {k: v for k, v in p.items() if k not in ("thoughtSignature", "thought_signature")}
                self.add(static, "other", role, ",".join(sorted(rest)), encode(rest), p)

    def settings(self):
        out = {}
        for path in SETTINGS[self.fmt]:
            v = self.q
            for k in path.split("."):
                v = v.get(k) if isinstance(v, dict) else None
            if v is not None:
                out[path] = v
        return encode(unmarked(out))


def mac(key, *fields):
    h = hmac.new(key, digestmod=hashlib.sha256)
    for f in fields:
        f = f if isinstance(f, bytes) else f.encode()
        h.update(len(f).to_bytes(8, "little") + f)
    return h.digest()[:16]


def describe(key, fmt, body):
    r = Request(fmt, body)
    for b in r.static + r.messages:
        b["fp"] = mac(key, "fp1", b["kind"], b["role"], b["name"], b["body"]).hex()
    chain = [bytes(16)]
    for b in r.messages:
        chain.append(mac(key, "ch1", chain[-1], bytes.fromhex(b["fp"])))
    compared = sorted(bytes.fromhex(b["fp"]) for b in r.static if b["kind"] != "client_meta")
    out = {
        "static": r.static,
        "messages": r.messages,
        "static_set": mac(key, "ss1", *compared).hex(),
        "static_digest": mac(key, "sd1", *[f for e in r.raw for f in e]).hex(),
        "chain": [c.hex() for c in chain[1:]],
        "markers": r.markers[:8],
        "settings": r.settings(),
        "settings_digest": mac(key, "se1", r.settings()).hex(),
    }
    if text(r.q.get("prompt_cache_key")):
        out["prompt_cache_key_digest"] = mac(key, "pk1", valid(r.q["prompt_cache_key"])).hex()
    return out


def received(got, sent):
    """The Received columns of a call whose body the gateway changed."""
    changed = lambda a, b: a if a != b else None
    last = lambda d: (d["chain"] or [bytes(16).hex()])[-1]
    return {
        "static_digest": changed(got["static_digest"], sent["static_digest"]),
        "chain_hash": changed(last(got), last(sent)),
        "settings_digest": changed(got["settings_digest"], sent["settings_digest"]),
        "prompt_cache_key": got.get("prompt_cache_key_digest"),
    }


def main():
    here = pathlib.Path(__file__).parent
    cases = json.loads((here / "cases.json").read_text())
    key = bytes.fromhex(cases["key"])
    vectors = [{**c, "want": describe(key, c["format"], c["body"])} for c in cases["cases"]]
    want = {v["name"]: v["want"] for v in vectors}
    for v in vectors:
        if "received" in v:
            v["want"]["received"] = received(want[v["received"]], v["want"])
    got = json.dumps({"key": cases["key"], "vectors": vectors}, indent=1, ensure_ascii=False) + "\n"
    path = here / "vectors.json"
    if "--check" in sys.argv:
        sys.exit(0 if path.read_text() == got else "vectors.json is out of date: run reference.py")
    path.write_text(got)


if __name__ == "__main__":
    main()
