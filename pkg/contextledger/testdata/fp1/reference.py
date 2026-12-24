#!/usr/bin/env python3
"""Reference implementation of the context ledger's fp_version 1.

It is written from the specification in pkg/contextledger/fingerprint.go and
shares no code with the gateway, so the vectors it writes test the Go code
against something other than itself. It favours clarity over speed.

    python3 reference.py            rewrite vectors.json from cases.json
    python3 reference.py --check    fail if vectors.json is out of date
    python3 reference.py --serve    answer requests, one JSON object a line
"""
import base64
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
STORED = ("previous_response_id", "conversation", "prompt")
SETTINGS = {
    "anthropic": ["tool_choice", "thinking", "output_config", "output_format", "speed", "context_management",
                  "container.skills"],
    "openai": ["tool_choice", "parallel_tool_calls", "reasoning_effort", "verbosity", "response_format",
               "prompt_cache_options"],
    "openai_responses": ["tool_choice", "parallel_tool_calls", "reasoning", "text", "context_management",
                         "prompt_cache_options"],
    "google_ai": ["toolConfig", "generationConfig.thinkingConfig", "generationConfig.responseSchema",
                  "generationConfig.responseJsonSchema", "generationConfig.responseMimeType"],
}
MAX_DEPTH = 512
MAX_NAME = 255
sys.setrecursionlimit(20000)


class NotCovered(Exception):
    pass


class Number:
    """A JSON number, kept as it was written."""

    def __init__(self, written):
        self.written = written


# JSON


def valid(s):
    return "".join("\ufffd" if 0xD800 <= ord(c) < 0xE000 else c for c in s)


def refuse(_):
    raise NotCovered("not JSON")


def parse(raw):
    try:
        v = json.loads(raw.decode("utf-8"), parse_int=Number, parse_float=Number, parse_constant=refuse,
                       object_pairs_hook=lambda pairs: dict((valid(k), e) for k, e in pairs))
    except (ValueError, RecursionError):
        raise NotCovered("not JSON")
    return checked(v, 1)


def checked(v, depth):
    if isinstance(v, (dict, list)) and depth > MAX_DEPTH:
        raise NotCovered("nested too deeply")
    if isinstance(v, str):
        return valid(v)
    if isinstance(v, list):
        return [checked(e, depth + 1) for e in v]
    if isinstance(v, dict):
        return {k: checked(e, depth + 1) for k, e in v.items()}
    return v


def quote(s):
    return '"' + "".join(SHORT.get(c) or ("\\u%04x" % ord(c) if c < " " else c) for c in s) + '"'


def encode(v, ordered=False):
    """Canonical JSON; ordered keeps the members in the order they were sent."""
    if v is None:
        return "null"
    if v is True or v is False:
        return "true" if v else "false"
    if isinstance(v, Number):
        return v.written
    if isinstance(v, str):
        return quote(v)
    if isinstance(v, list):
        return "[" + ",".join(encode(e, ordered) for e in v) + "]"
    items = list(v.items())
    if not ordered:
        items.sort(key=lambda kv: kv[0].encode())
    return "{" + ",".join(quote(k) + ":" + encode(e, ordered) for k, e in items) + "}"


# reading members


def typed(v, *types):
    """v, which is None or of one of the types, if any are given."""
    if types and v is not None and type(v) not in types:
        raise NotCovered("a member of another type than documented")
    return v


def member(o, name, *types):
    return typed(o.get(name), *types)


def string(o, name):
    return member(o, name, str) or ""


def first(o, *names):
    """The first of the string members that is not empty."""
    return next((v for v in [string(o, n) for n in names] if v), "")


def objects(v):
    for e in v or []:
        if type(e) is not dict:
            raise NotCovered("a member of another type than documented")
    return v or []


def either(o, camel, snake, *types):
    """A member Google accepts in two spellings."""
    v = o.get(camel)
    return typed(o.get(snake) if v is None else v, *types)


def loose(v):
    """Google accepts a lone object where it documents a list."""
    return objects([v] if type(typed(v, dict, list)) is dict else v)


# markers


def unmarked(o):
    return {k: e for k, e in o.items() if k not in MARKERS}


def ttl(marker):
    m = re.fullmatch(r"([0-9]{1,6})([smh])", marker["ttl"]) if type(marker) is dict and type(marker.get("ttl")) is str else None
    return int(m[1]) * {"s": 1, "m": 60, "h": 3600}[m[2]] if m else 0


def marks(*places):
    return [ttl(o[k]) for o in places if type(o) is dict for k in MARKERS if o.get(k) is not None]


def element(o):
    """An element without the markers a vendor accepts on it and on the
    elements of its source, and these markers."""
    found, out = marks(o), unmarked(o)
    source = out.get("source")
    if type(source) is dict and type(source.get("content")) is list:
        found += marks(*source["content"])
        out["source"] = {**source, "content": [unmarked(e) if type(e) is dict else e for e in source["content"]]}
    return out, found


def bare(o):
    return {k: e for k, e in o.items() if k not in IGNORED}


# bodies: (form, body)


def value(v):
    """Arguments and similar: a string is text, everything else JSON."""
    if v is None:
        return "text", ""
    return ("text", v) if type(v) is str else ("json", encode(v))


def result(v):
    """The content of a tool result, and the markers in it."""
    if type(v) is not list:
        return value(v), []
    if len(v) == 1 and type(v[0]) is dict and v[0].get("type") in TEXT:
        return ("text", string(v[0], "text")), marks(v[0])
    out, found = [], []
    for e in v:
        if type(e) is dict:
            e, m = element(e)
            e, found = bare(e), found + m
        out.append(e)
    return ("json", encode(out)), found


class Reader:
    def __init__(self, fmt):
        self.fmt = fmt
        self.static, self.messages, self.raw, self.markers = [], [], [], []
        self.leading = True
        self.response = False

    def add(self, static, kind, role, name, body, raw, found=(), tool_id=""):
        form, body = body
        if len(name.encode()) > MAX_NAME or "\0" in name:
            raise NotCovered("a name that cannot be stored")
        if kind in ("text", "reasoning") and form == "text" and body == "":
            return
        blocks, part = (self.static, "static") if static else (self.messages, "messages")
        self.markers += [{"part": part, "block": len(blocks), "ttl_seconds": t} for t in found]
        block = {"kind": kind, "role": role, "name": name, "form": form, "body": body}
        blocks.append({**block, "tool_id": tool_id} if tool_id else block)
        if static and kind != "client_meta":
            self.raw.append((kind, role, encode(raw, True)))

    # tools

    def tools(self, ts, role="", static=True, prefix=""):
        for t in objects(ts):
            name, places, out = "", [t], unmarked(t)
            for k in ("function", "custom"):
                inner = member(t, k, dict)
                if inner is not None:
                    name, out[k] = string(inner, "name"), unmarked(inner)
                    places.append(inner)
                    break
            else:
                name = string(t, "name")
            name = prefix + (name or string(t, "type"))
            nested = None
            if t.get("type") == "namespace":
                nested = member(t, "tools", list)
                if nested is not None:
                    del out["tools"]
            self.add(static, "tool_def", role, name, ("json", encode(out)), out, marks(*places))
            if nested is not None:
                self.tools(nested, role, static, name + "/")

    # content elements and Responses items

    def content(self, role, c):
        if type(c) is str:
            c = [{"type": "text", "text": c}]
        for e in objects(typed(c, str, list)):
            self.element(role, e)

    def element(self, role, e):
        static, t = self.leading, string(e, "type")
        out, found = element(e)
        name = string(e, "name")
        space = first(e, "namespace", "server_name")
        if space:
            name = space + "/" + name

        def add(kind, name, body, found=found, tool_id=""):
            self.add(static, kind, role, name, body, out, found, tool_id)

        call_id = string(e, "call_id")
        if t in TEXT:
            body = string(e, "text")
            meta = static and self.fmt == "anthropic" and body.startswith(BILLING) and "\n" not in body
            add("client_meta" if meta else "text", "", ("text", body))
        elif t in ("tool_use", "server_tool_use", "mcp_tool_use"):
            add("tool_call", name, value(e.get("input")), tool_id=string(e, "id"))
        elif t == "function_call":
            add("tool_call", name, value(e.get("arguments")), tool_id=call_id)
        elif t == "custom_tool_call":
            add("tool_call", name, value(e.get("input")), tool_id=call_id)
        elif t == "tool_search_call":
            add("tool_call", "tool_search", value(e.get("arguments")), tool_id=call_id)
        elif t == "image_generation_call" and not string(e, "result") and not self.response:
            raise NotCovered("an image the vendor stores")
        elif t.endswith("_call"):
            add("tool_call", name or t, ("json", encode(bare(out))), tool_id=call_id)
        elif t == "tool_search_output":
            tools = objects(member(e, "tools", list))
            add("tool_result", "", ("json", encode([unmarked(x) for x in tools])), found + marks(*tools), call_id)
        elif t == "tool_result" or t.endswith("_tool_result"):
            (form, body), more = result(e.get("content"))
            if member(e, "is_error", bool):
                form = "error_" + form
            add("tool_result", "", (form, body), found + more, string(e, "tool_use_id"))
        elif t.endswith("_output"):
            body, more = result(e.get("output"))
            add("tool_result", "", body, found + more, call_id)
        elif t in ("thinking", "redacted_thinking", "reasoning"):
            sealed = first(e, "signature", "data", "encrypted_content")
            if not sealed and t == "reasoning" and not self.response and not member(e, "content", list):
                raise NotCovered("reasoning the vendor stores")
            rest = {k: v for k, v in bare(out).items() if k != "type"}
            add("reasoning", "", ("text", sealed) if sealed else ("json", encode(rest)))
        elif t == "item_reference":
            raise NotCovered("an item the vendor stores")
        else:
            add("other", t, ("json", encode(bare(out))))

    # requests

    def request(self, q):
        getattr(self, self.fmt)(q)
        if self.fmt == "anthropic":
            top = [{"part": "request", "block": 0, "ttl_seconds": t} for t in marks({"cache_control": q.get("cache_control")})]
            self.markers = top + self.markers

    def anthropic(self, q):
        self.tools(member(q, "tools", list))
        self.content("system", q.get("system"))
        self.leading = False
        for m in objects(member(q, "messages", list)):
            self.content(ROLES.get(string(m, "role"), "user"), m.get("content"))

    def openai(self, q):
        self.tools(member(q, "tools", list))
        self.tools(member(q, "functions", list))
        for m in objects(member(q, "messages", list)):
            self.chat_message(m)

    def chat_message(self, m):
        wire = string(m, "role")
        role = ROLES.get(wire, "user")
        self.leading = self.leading and role in ("system", "developer")
        if member(m, "audio", dict) is not None and not self.response:
            raise NotCovered("audio the vendor stores")
        if wire in ("tool", "function"):
            body, found = result(typed(m.get("content"), str, list))
            self.add(False, "tool_result", role, "", body, None, marks(m) + found, string(m, "tool_call_id"))
            return
        thought = first(m, "reasoning_content", "reasoning")
        self.add(self.leading, "reasoning", role, "", ("text", thought), {"type": "reasoning", "text": thought})
        self.content(role, m.get("content"))
        refusal = string(m, "refusal")
        if refusal:
            self.add(self.leading, "other", role, "refusal", ("text", refusal), {"type": "refusal", "refusal": refusal})
        for c in objects(member(m, "tool_calls", list)):
            self.chat_call(role, c)
        old = member(m, "function_call", dict)
        if old is not None:
            self.chat_call(role, {"function": old})

    def chat_call(self, role, c):
        out = unmarked(c)
        for k, arguments in (("function", "arguments"), ("custom", "input")):
            f = member(c, k, dict)
            if f is not None:
                name, body = string(f, "name"), value(f.get(arguments))
                break
        else:
            name, body = string(c, "type"), ("json", encode(bare(out)))
        self.add(self.leading, "tool_call", role, name, body, out, marks(c), string(c, "id"))

    def openai_responses(self, q):
        for k in STORED:
            if q.get(k) is not None:
                raise NotCovered("context the vendor stores")
        self.tools(member(q, "tools", list))
        self.content("system", member(q, "instructions", str))
        items = member(q, "input", str, list)
        self.items([{"role": "user", "content": items}] if type(items) is str else items)

    def items(self, items):
        for i in objects(items):
            t, role = string(i, "type"), ROLES.get(string(i, "role"), "user")
            if not t and not string(i, "role"):
                raise NotCovered("an item the vendor stores")
            if t == "additional_tools":
                self.tools(member(i, "tools", list), role, self.leading)
                continue
            if t not in ("", "message"):
                role = "user" if t.endswith("_output") else "assistant"
            self.leading = self.leading and role in ("system", "developer")
            if t in ("", "message"):
                self.content(role, i.get("content"))
            else:
                self.element(role, i)

    def google_ai(self, q):
        if either(q, "cachedContent", "cached_content") is not None:
            raise NotCovered("context the vendor stores")
        for t in loose(q.get("tools")):
            for k, v in t.items():
                if k in ("functionDeclarations", "function_declarations"):
                    for f in loose(v):
                        self.add(True, "tool_def", "", string(f, "name"), ("json", encode(f)), f)
                elif v is not None:
                    self.add(True, "tool_def", "", k, ("json", encode(v)), {k: v})
        system = either(q, "systemInstruction", "system_instruction", dict)
        if system is not None:
            self.google_parts("system", system)
        self.leading = False
        for m in loose(q.get("contents")):
            self.google_parts(ROLES.get(string(m, "role"), "user"), m)

    def google_parts(self, role, m):
        for p in loose(m.get("parts")):
            call = either(p, "functionCall", "function_call", dict)
            answer = either(p, "functionResponse", "function_response", dict)
            text, thought = member(p, "text", str), member(p, "thought", bool)
            add = lambda kind, name, body, tool_id="": self.add(self.leading, kind, role, name, body, p, (), tool_id)
            if call is not None:
                add("tool_call", string(call, "name"), value(call.get("args")), string(call, "id"))
            elif answer is not None:
                rest = {k: v for k, v in answer.items() if k not in ("id", "name")}
                add("tool_result", string(answer, "name"), ("json", encode(rest)), string(answer, "id"))
            elif text is not None:
                add("reasoning" if thought else "text", "", ("text", text))
            else:
                rest = {k: v for k, v in p.items() if k not in ("thoughtSignature", "thought_signature")}
                add("other", ",".join(sorted(rest, key=str.encode)), ("json", encode(rest)))

    def settings(self, q):
        out = {}
        for path in SETTINGS[self.fmt]:
            v = q
            for k in path.split("."):
                if v is not None:
                    v = typed(v, dict).get(k) if self.fmt != "google_ai" else either(typed(v, dict), k, snake(k))
            if v is not None:
                out[path] = v
        return encode(out)

    # responses

    def reply(self, q):
        self.leading, self.response = False, True
        if self.fmt == "anthropic":
            self.content("assistant", q.get("content"))
        elif self.fmt == "openai":
            for c in objects(member(q, "choices", list)):
                m = member(c, "message", dict)
                if m is not None:
                    self.chat_message({**m, "role": "assistant"})
        elif self.fmt == "openai_responses":
            self.items(member(q, "output", list))
        else:
            for c in loose(q.get("candidates")):
                m = member(c, "content", dict)
                if m is not None:
                    self.google_parts("assistant", m)


def snake(camel):
    return re.sub("[A-Z]", lambda m: "_" + m[0].lower(), camel)


def mac(key, *fields):
    h = hmac.new(key, digestmod=hashlib.sha256)
    for f in fields:
        f = f if isinstance(f, bytes) else f.encode()
        h.update(len(f).to_bytes(8, "little") + f)
    return h.digest()[:16]


def covered(b):
    """The part of a block's body that its fingerprint covers."""
    if b["kind"] == "tool_call" and b["name"] in ("Bash", "bash"):
        try:
            args = parse(b["body"].encode())
        except NotCovered:  # a text need not be JSON
            args = None
        if type(args) is dict:
            return encode({k: v for k, v in args.items() if k != "description"})
    return b["body"]


def describe(key, fmt, raw, response=False):
    try:
        q = parse(raw)
        if type(q) is not dict:
            raise NotCovered("not an object")
        r = Reader(fmt)
        if response:
            r.reply(q)
        else:
            r.request(q)
            settings, cache_key = r.settings(q), string(q, "prompt_cache_key") if fmt.startswith("openai") else ""
    except NotCovered:
        return {"not_covered": True}
    for b in r.static + r.messages:
        b["fp"] = mac(key, "fp1", b["kind"], b["role"], b["name"], b["form"], covered(b)).hex()
    if response:
        return {"output": r.messages}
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
        "settings": settings,
        "settings_digest": mac(key, "se1", settings).hex(),
    }
    if cache_key:
        out["prompt_cache_key_digest"] = mac(key, "pk1", cache_key).hex()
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


def serve(key):
    for line in sys.stdin:
        q = json.loads(line)
        got = describe(key, q["format"], base64.b64decode(q["body"]), q["response"])
        print(json.dumps(got), flush=True)


def main():
    here = pathlib.Path(__file__).parent
    cases = json.loads((here / "cases.json").read_text())
    key = bytes.fromhex(cases["key"])
    if "--serve" in sys.argv:
        return serve(key)
    vectors = [{**c, "want": describe(key, c["format"], c["body"].encode(), c.get("response", False))} for c in cases["cases"]]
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
