# Workload Identity with SPIFFE (Enterprise)

A workload that has a [SPIFFE](https://spiffe.io) identity, for example from SPIRE, can call a Microgateway without a stored key. It proves its SPIFFE ID with an SVID, and the request runs as the [Agent](./agent-identity.md#agents) that ID is bound to, at the `attested` [assurance level](./agent-identity.md#assurance-levels).

| SVID | How the workload sends it |
|---|---|
| JWT-SVID | As a bearer token: `Authorization: Bearer <JWT-SVID>` |
| X.509-SVID | As its client certificate, over mutual TLS |

**Where it applies.** Microgateways managed by AI Studio, in the Enterprise Edition. AI Studio's embedded gateway does not accept SVIDs.

A workload whose platform signs grants instead of SVIDs can use [Workload Authorization Grants](./workload-authorization-grants.md) (preview).

## Set it up

1. **Add the trust domain.** In **Token Authentication**, add it under **SPIFFE trust domains**, with its [bundle](#the-trust-domain-s-bundle).
2. **Bind the SPIFFE ID to an Agent.** Add a `spiffe` [identity binding](./agent-identity.md#identity-bindings). An ID can be bound to one Agent only.
3. **Turn token authentication on** for the endpoint, and leave its accepted issuers empty. An endpoint that names its issuers refuses every SVID.
4. **For X.509-SVIDs**, tell the Microgateway where client certificates come from: [its own TLS listener](#mutual-tls-on-the-microgateway), or [a load balancer in front of it](#behind-a-load-balancer).

[Push the configuration](./edge-gateways.md#pushing-configuration) to the Microgateways after steps 1 and 3. A new or newly approved Agent, and its binding, then need no push: they reach connected Microgateways within seconds, although AI Studio shows the Microgateways as Pending until the next push. Both AI Studio and the Microgateway must run 2.4 or later for that.

To let only attested workloads in, set the endpoint's [minimum assurance](./agent-identity.md#identity-requirements-enterprise) to `attested`, and push the configuration again. An endpoint without token authentication accepts no SVID, so a minimum of `attested` there refuses everybody.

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
| A user's token | Both: the Agent acts for the user. See below. |
| A token without a user, such as one from the client credentials grant | Both must name the same Agent: the token's client must be bound to the Agent of the certificate. The request then runs as that Agent, at assurance `attested`. Otherwise it is refused. |

**With a user's token**, the Agent of the certificate acts for that user, at assurance `attested`. The request may use only what [both the user and the Agent may use](./agent-identity.md#what-an-agent-may-reach-for-a-user). It is refused when the token belongs to another Agent, or names an actor that is not this Agent. When the token's client is bound to an ordinary App, the request runs as that App and is limited to it as well.

**With any token**, a certificate that has a SPIFFE ID and fails its check refuses the request. The token alone is not enough then.

An endpoint that names its accepted issuers accepts no SVID. There the token decides alone, and the certificate is not looked at.

> Many SDKs always send an API key, even a placeholder. If your endpoint accepts App keys, turn **App keys** off for it or have the workload send none. Otherwise the placeholder is taken for an App key and refused.

## Behind a load balancer

A load balancer that ends the clients' TLS connections can pass their certificate on in a request header. The Microgateway doesn't need its own TLS listener for this.

::: danger The load balancer must set or remove the header on every request
A certificate is public. If the load balancer lets a header through that the client wrote, anybody who has seen a workload's certificate can act as that workload. The Microgateway cannot tell the difference.

- **Name only the load balancers in `SPIFFE_X509_TRUSTED_PROXIES`.** Anyone who can connect from a trusted address can claim any certificate they have a copy of.
- **Remove or overwrite both headers**: the one with the certificate, and with `rfc9440` also the one with `-Chain`.
- Don't let clients in before the [forged header test](#test-with-a-forged-header) has passed.
:::

1. Configure the load balancer: see [nginx](#nginx), [Envoy](#envoy) and [AWS Application Load Balancer](#aws-application-load-balancer).
2. Set the header, and the addresses to trust, on the Microgateway.
3. Run the [forged header test](#test-with-a-forged-header). This step is required.

| Variable | Default | Meaning |
|---|---|---|
| `SPIFFE_X509_HEADER` | none | The header's name. Empty: no header is read. It cannot be a header that the Microgateway itself uses, such as `Authorization` or any `X-Tyk-` header. |
| `SPIFFE_X509_HEADER_FORMAT` | `pem` | `pem`: URL-encoded PEM. `rfc9440`: `Client-Cert` as in RFC 9440, with intermediates in the header of the same name plus `-Chain`. |
| `SPIFFE_X509_TRUSTED_PROXIES` | none | The load balancers' addresses or CIDR ranges, separated by commas. Required. The widest ranges accepted are `/8` for IPv4 and `/16` for IPv6. |

The header is read only on connections from the trusted addresses, and is removed from every request before it goes any further. `X-Forwarded-For` plays no part. From a trusted address, an empty header means that the client has no certificate, and a malformed or repeated one is refused. So is one with more than 10 certificates or 64 KiB, intermediates included.

Don't use `X-Forwarded-Client-Cert`: its format is not supported.

### Certificates with intermediates

nginx and Envoy 1.40 pass on only the client's own certificate, without its intermediates. A workload whose certificate needs an intermediate is therefore refused behind them. This is the case with a SPIRE server that has an `UpstreamAuthority`: its own CA is an intermediate. Such workloads work when they connect [directly to the Microgateway](#mutual-tls-on-the-microgateway).

An AWS Application Load Balancer in `verify` mode also passes on only the client's own certificate. In `passthrough` mode it passes on the whole chain, according to AWS. We have not tested that with an intermediate.

### nginx

Tested with nginx 1.29.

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

Set the header in every `location` that leads to the Microgateway: a `location` with a `proxy_set_header` of its own inherits none. On the Microgateway:

```bash
SPIFFE_X509_HEADER=X-Client-Cert
SPIFFE_X509_TRUSTED_PROXIES=10.0.1.0/24   # nginx
```

### Envoy

Tested with Envoy 1.40.2. On the listener's TLS context:

```yaml
require_client_certificate: false
common_tls_context:
  validation_context:
    trust_chain_verification: ACCEPT_UNTRUSTED   # the Microgateway checks it
```

On the virtual host:

```yaml
request_headers_to_remove: ["x-client-cert"]   # required
request_headers_to_add:
- header: { key: x-client-cert, value: "%DOWNSTREAM_PEER_CERT%" }
  append_action: OVERWRITE_IF_EXISTS_OR_ADD
```

**Don't leave out `request_headers_to_remove`.** For a client without a certificate Envoy has nothing to add, so it would pass on the header the client wrote. The settings on the Microgateway are the same as for nginx, with Envoy's addresses.

### AWS Application Load Balancer

Tested in December 2026 with X.509-SVIDs from SPIRE, in both mutual TLS modes, with the format `pem`.

| | `passthrough` | `verify` |
|---|---|---|
| **`SPIFFE_X509_HEADER`** | `X-Amzn-Mtls-Clientcert` | `X-Amzn-Mtls-Clientcert-Leaf` |
| **The load balancer checks** | Only that the client holds the certificate's private key | Also that the certificate is valid now and comes from a CA in its trust store |
| **The Microgateway checks** | Everything else: CA, validity, trust domain, SPIFFE ID and Agent | The same |
| **A client without a certificate** | Is let through, and can use another credential | Cannot connect |
| **Trust store** | None | Must follow every change of SPIRE's CA |

`passthrough` is easier to run, because there is no trust store to keep up to date. With `verify`, a workload whose CA is missing from the trust store cannot connect. SPIRE's own CA changes [about every 20 hours by default](#the-trust-domain-s-bundle).

::: warning Forward to the Microgateway from HTTPS listeners only
A plain HTTP listener must never forward to the Microgateway. It may only redirect to HTTPS.
:::

**1. Create the listener**, here with `passthrough`:

```bash
aws elbv2 create-listener --load-balancer-arn "$ALB_ARN" \
  --protocol HTTPS --port 443 \
  --ssl-policy ELBSecurityPolicy-TLS13-1-2-2021-06 \
  --certificates "CertificateArn=$SERVER_CERT_ARN" \
  --default-actions "Type=forward,TargetGroupArn=$TARGET_GROUP_ARN" \
  --mutual-authentication Mode=passthrough
```

For `verify`, create a trust store from SPIRE's CA certificates (`spire-server bundle show -format pem`) in an S3 bucket, and use it in the listener's last option. We tested with a file that held only the CA certificates that were still valid, so leave out expired ones:

```bash
aws elbv2 create-trust-store --name spire \
  --ca-certificates-bundle-s3-bucket "$BUCKET" \
  --ca-certificates-bundle-s3-key ca.pem

# In create-listener:
#   --mutual-authentication "Mode=verify,TrustStoreArn=$TRUST_STORE_ARN,IgnoreClientCertificateExpiry=false"
```

When SPIRE's CA changes, upload the new file and run `aws elbv2 modify-trust-store` with `--trust-store-arn` and the same two bucket options.

**2. Drop invalid header names.** This setting is off by default:

```bash
aws elbv2 modify-load-balancer-attributes --load-balancer-arn "$ALB_ARN" \
  --attributes Key=routing.http.drop_invalid_header_fields.enabled,Value=true
```

The load balancer removes or replaces headers with these names that the client wrote. Without the setting, it still passes on spellings with underscores, such as `X_Amzn_Mtls_Clientcert`. The Microgateway ignores those, but a proxy in between that turns `_` into `-` would make them count. Don't put such a proxy in between.

**3. Let only the load balancer reach the Microgateway.** This rule for the Microgateway's security group accepts connections from the load balancer's security group. Remove other rules that open the port:

```bash
aws ec2 authorize-security-group-ingress --group-id "$GATEWAY_SG" --ip-permissions \
  "[{\"IpProtocol\":\"tcp\",\"FromPort\":8080,\"ToPort\":8080,\"UserIdGroupPairs\":[{\"GroupId\":\"$ALB_SG\"}]}]"
```

**4. Set the Microgateway's variables.** Trust only the load balancer's subnets. If you can, use subnets that hold only the load balancer: anything else in them that can reach the Microgateway could claim any certificate, which is why step 3 is required.

```bash
SPIFFE_X509_HEADER=X-Amzn-Mtls-Clientcert   # with verify: X-Amzn-Mtls-Clientcert-Leaf
SPIFFE_X509_TRUSTED_PROXIES=10.0.1.0/26,10.0.1.64/26   # the load balancer's subnets
```

**5. Run the [forged header test](#test-with-a-forged-header)** on your own setup before you let clients in, and again after every change.

Not tested:

- certificate revocation lists;
- a change of the CA in a trust store that is in use;
- CloudFront or a Network Load Balancer in front of the Application Load Balancer;
- the subnets as trusted addresses: in our test, the Microgateway trusted the single address of a recording proxy behind the load balancer.

### Test with a forged header

Use a workload that has access: its certificate `svid.pem` and its key `svid.key`. Use one URL for the whole test, and send no other credential. SPIRE's certificates are valid for an hour by default, so fetch a new one and run all the steps while it is valid.

```bash
URL=https://gateway.example.com/llm/rest/my-llm/v1/chat/completions
BODY='{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}'
FORGED="X-Client-Cert: $(jq -rn --rawfile c svid.pem '$c|@uri')"   # the header you configured

# 1. The workload itself: must get in
curl -si "$URL" -H 'Content-Type: application/json' -d "$BODY" --cert svid.pem --key svid.key

# 2. The forged header, without a client certificate: must be refused
curl -si "$URL" -H 'Content-Type: application/json' -d "$BODY" -H "$FORGED"

# 3. The forged header, with another client's certificate: must be refused
curl -si "$URL" -H 'Content-Type: application/json' -d "$BODY" -H "$FORGED" --cert other.pem --key other.key

# 4. The workload itself again: must still get in
curl -si "$URL" -H 'Content-Type: application/json' -d "$BODY" --cert svid.pem --key svid.key
```

`other.pem` is the certificate of a client that is not bound to an Agent.

- **Steps 1 and 4 must return the model's answer.** If they don't, the test says nothing: the certificate may have expired, or the endpoint may not accept it. Fix that and start again.
- **Steps 2 and 3 must be refused**, with 401 or because the connection fails. If either gets another answer, clients can act as your workloads: unset `SPIFFE_X509_HEADER` until the load balancer is fixed.

Repeat the test whenever you change the load balancer.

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

> A Microgateway keeps a fetched bundle in memory only. If it restarts while the bundle endpoint is unreachable, it answers that trust domain's SVIDs with 503 until it can fetch the bundle. It tries again after 5 seconds, then at growing intervals of up to 5 minutes. It does the same when the bundle it holds has become too old. A static bundle is not affected.

> With a bundle endpoint, a Microgateway that gets an SVID signed with a key it doesn't know fetches the bundle again, but at most once every 5 minutes. If you rotate a key by force, before its successor was published in the bundle, new SVIDs can get 401 `invalid_token` until that fetch.

The `https_spiffe` profile is not supported. Use one of the two sources above.

> With an `UpstreamAuthority`, see also [Certificates with intermediates](#certificates-with-intermediates).

## Refusals

A certificate or JWT-SVID that fails its check is answered with 401 `invalid_token`. The reason is in the Microgateway's log and on the request's span, not in the answer. A suspended Agent gets 403 `agent_suspended`. A token that does not go with the certificate is logged with the reason `agent_mismatch`.

The answer is 503 `credential_check_unavailable` with `Retry-After` when the Microgateway has no usable bundle for the trust domain: it was never fetched, or it is too old. The same goes for the signing keys of a token's issuer. A Microgateway that is cut off from AI Studio also gives this answer once `EDGE_CREDENTIAL_SYNC_MAX_AGE` has passed; see [Revocation](./token-authentication.md#revocation). The client should retry.

Behind nginx, an expired or not yet valid certificate is refused by nginx itself, with 400 `The SSL certificate error`, also with `ssl_verify_client optional_no_ca`. Such a request never reaches the Microgateway, so its log has no entry for it.

The Microgateway does not start when `SPIFFE_X509_ENABLED` or `SPIFFE_X509_HEADER` is set in the Community Edition, or when a setting they need is missing. The error says which.
