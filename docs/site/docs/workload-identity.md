# Workload Identity with SPIFFE (Enterprise)

A workload that has a [SPIFFE](https://spiffe.io) identity, for example from SPIRE, can call a Microgateway without a stored key. It proves its SPIFFE ID with an SVID, and the request runs as the [Agent](./agent-identity.md#agents) that ID is bound to, at the `attested` [assurance level](./agent-identity.md#assurance-levels).

| SVID | How the workload sends it |
|---|---|
| JWT-SVID | As a bearer token: `Authorization: Bearer <JWT-SVID>` |
| X.509-SVID | As its client certificate, over mutual TLS |

**Where it applies.** Microgateways managed by AI Studio, in the Enterprise Edition. AI Studio's embedded gateway does not accept SVIDs.

## Set it up

1. **Add the trust domain.** In **Token Authentication**, add it under **SPIFFE trust domains**, with its [bundle](#the-trust-domain-s-bundle).
2. **Bind the SPIFFE ID to an Agent.** Add a `spiffe` [identity binding](./agent-identity.md#identity-bindings). An ID can be bound to one Agent only.
3. **Turn token authentication on** for the endpoint, and leave its accepted issuers empty. An endpoint that names its issuers refuses every SVID.
4. **For X.509-SVIDs**, tell the Microgateway where client certificates come from: [its own TLS listener](#mutual-tls-on-the-microgateway), or [a load balancer in front of it](#behind-a-load-balancer).

To let only attested workloads in, set the endpoint's [minimum assurance](./agent-identity.md#identity-requirements-enterprise) to `attested`. An endpoint without token authentication accepts no SVID, so a minimum of `attested` there refuses everybody.

## Mutual TLS on the Microgateway

| Variable | Default | Meaning |
|---|---|---|
| `SPIFFE_X509_ENABLED` | `false` | Ask clients for a certificate, and accept X.509-SVIDs. Needs `TLS_ENABLED=true` and `GATEWAY_MODE=edge`. |

A client certificate is optional. Clients without one use their other credentials as before. A certificate without a `spiffe://` URI is ignored. Browsers may ask their user to choose a certificate once this is on.

The certificate must:

- hold exactly one URI, the SPIFFE ID of a workload, in an enabled trust domain;
- be issued by a CA in that trust domain's bundle, directly or through intermediates the client sends;
- be within its dates.

The audiences of the trust domain don't apply, because a certificate has none.

The Microgateway checks the certificate on every request, not once per connection. When you suspend the Agent, remove the binding or remove the trust domain, the next request is refused, also on a connection that is already open. A response that is being streamed runs to its end.

### With another credential

| The request also has | What decides |
|---|---|
| An App key, and the endpoint accepts App keys | The App key, at assurance `key`. An endpoint that requires `attested` refuses the request. |
| An App key, and the endpoint does not accept App keys | The certificate |
| A token | The token. If the certificate has a SPIFFE ID and fails its check, the request is refused. |

> Many SDKs always send an API key, even a placeholder. If your endpoint accepts App keys, turn **App keys** off for it or have the workload send none. Otherwise the placeholder is taken for an App key and refused.

## Behind a load balancer

A load balancer that ends the clients' TLS connections can pass their certificate on in a request header. The Microgateway doesn't need its own TLS listener for this.

| Variable | Default | Meaning |
|---|---|---|
| `SPIFFE_X509_HEADER` | none | The header's name. Empty: no header is read. |
| `SPIFFE_X509_HEADER_FORMAT` | `pem` | `pem`: URL-encoded PEM. `rfc9440`: `Client-Cert` as in RFC 9440, with intermediates in the header of the same name plus `-Chain`. |
| `SPIFFE_X509_TRUSTED_PROXIES` | none | The load balancers' addresses or CIDR ranges, separated by commas. Required. |

The header is read only on connections from the trusted addresses, and is removed from every request before it goes any further. `X-Forwarded-For` plays no part. From a trusted address, an empty header means that the client has no certificate, and a malformed or repeated one is refused.

::: danger The load balancer must set or remove the header on every request
A certificate is public. If the load balancer lets a header through that the client wrote, anybody who has seen a workload's certificate can act as that workload. Trust only addresses that clients cannot connect from, and [test it](#test-it).
:::

Don't use `X-Forwarded-Client-Cert`: its format is not supported.

### nginx

```nginx
server {
  listen 443 ssl;
  ssl_certificate     /etc/nginx/tls.crt;
  ssl_certificate_key /etc/nginx/tls.key;
  # Ask for a client certificate. The Microgateway checks it.
  ssl_verify_client optional_no_ca;

  location / {
    proxy_pass http://microgateway:8080;
    # Replaces the client's own header, and removes it without a certificate.
    proxy_set_header X-Client-Cert $ssl_client_escaped_cert;
  }
}
```

```bash
SPIFFE_X509_HEADER=X-Client-Cert
SPIFFE_X509_TRUSTED_PROXIES=10.0.1.0/24   # nginx
```

Set the header in every `location` that leads to the Microgateway: a `location` with a `proxy_set_header` of its own inherits none. nginx passes the client's certificate without its intermediates.

### Envoy

On the listener's TLS context:

```yaml
require_client_certificate: false
common_tls_context:
  validation_context:
    trust_chain_verification: ACCEPT_UNTRUSTED   # the Microgateway checks it
```

On the virtual host:

```yaml
request_headers_to_remove: ["x-client-cert"]
request_headers_to_add:
- header: { key: x-client-cert, value: "%DOWNSTREAM_PEER_CERT%" }
  append_action: OVERWRITE_IF_EXISTS_OR_ADD
```

`request_headers_to_remove` is required. For a client without a certificate Envoy has nothing to add, so without it the client's own header is passed on. The settings are the same as for nginx, with Envoy's addresses. `%DOWNSTREAM_PEER_CERT%` holds the client's certificate without its intermediates.

### AWS Application Load Balancer

Use mutual TLS in **verify** mode, with a trust store that holds the trust domain's CAs:

```bash
SPIFFE_X509_HEADER=X-Amzn-Mtls-Clientcert-Leaf
SPIFFE_X509_TRUSTED_PROXIES=10.0.0.0/20   # the load balancer's subnets
```

AWS does not document what the load balancer does with an `X-Amzn-Mtls-*` header that the client sends. Verify mode is meant for clients that all have a certificate, so the load balancer always sets the header itself. In **passthrough** mode (`X-Amzn-Mtls-Clientcert`, with intermediates) clients without a certificate may get through too, so do not use it unless the test below refuses the forged header. The trust store has to follow the CA rotation of your trust domain.

We tested nginx 1.29 and Envoy 1.40 with these configurations. We have not tested the Application Load Balancer.

### Test it

Send a real workload certificate, `svid.pem`, in the header, without using it for the connection:

```bash
curl -si https://gateway.example.com/llm/rest/my-llm/v1/chat/completions \
  -H "X-Client-Cert: $(jq -rn --rawfile c svid.pem '$c|@uri')" \
  -H 'Content-Type: application/json' -d '{"model":"gpt-4o","messages":[]}'
```

Use the header name you configured. The answer must be 401 or a failed connection. Any other answer means that clients can act as your workloads. With an Application Load Balancer, also run it with another workload's certificate for the connection (`--cert`, `--key`).

## The trust domain's bundle

| Source | Use it for |
|---|---|
| **Bundle endpoint (`https_web`)** | Trust domains whose CA rotates, such as SPIRE's. Each Microgateway fetches and refreshes the bundle. |
| **Static bundle** | A CA that stays the same. Paste the output of `spire-server bundle show -format spiffe`. |

> A SPIRE server with its own self-signed CA replaces that CA about every 20 hours by default (`ca_ttl` is 24 hours). A pasted bundle stops working within a day. Use the bundle endpoint, or an `UpstreamAuthority`, whose root stays in the bundle.

For the bundle endpoint, give SPIRE's `https_web` profile a serving certificate, and paste the CA of that certificate into **CA bundle** if it is a private one:

```hcl
federation {
  bundle_endpoint {
    address = "0.0.0.0"
    port    = 8443
    profile "https_web" {
      serving_cert_file {
        cert_file_path = "/opt/spire/conf/bundle.crt"
        key_file_path  = "/opt/spire/conf/bundle.key"
      }
    }
  }
}
```

The `https_spiffe` profile is not supported.

> With an `UpstreamAuthority`, workloads send SPIRE's own CA as an intermediate. nginx and Envoy 1.40 don't pass intermediates on, so such workloads are refused behind them. Let them connect to the Microgateway directly.

## Refusals

A certificate or JWT-SVID that fails its check is answered with 401 `invalid_token`. The reason is in the Microgateway's log and on the request's span, not in the answer. A suspended Agent gets 403 `agent_suspended`.

The Microgateway does not start when `SPIFFE_X509_ENABLED` or `SPIFFE_X509_HEADER` is set in the Community Edition, or when a setting they need is missing. The error says which.
