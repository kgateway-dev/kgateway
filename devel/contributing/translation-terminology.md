# Translation terminology

Use this guide for PR titles and descriptions, release notes, review comments,
code comments, and test descriptions about Gateway API → IR → Envoy translation.
It applies to human and AI authors.

**Name the layer when it could be confused; name the matching stage when it matters.**
Prefer a precise two-word term over a bare noun plus an explanatory paragraph.

## Short, distinct terms

| Say | Meaning |
|---|---|
| **Gateway listener** | A Gateway API listener entry, such as `Gateway.spec.listeners[]`, not an Envoy resource. Use “Gateway API listener” on first mention if needed. |
| **Envoy listener** | The generated xDS `Listener` containing filter chains. Do not assume one per Gateway listener. |
| **IR listener / IR virtual host** | A translation representation. Use an exact type, such as `ir.ListenerIR` or `ir.VirtualHost`, when discussing its fields or behavior. |
| **Gateway listener hostname** | The configured listener `hostname`. Its matching role depends on the protocol; it is not inherently an SNI value. |
| **HTTPRoute hostname** | A configured `HTTPRoute.spec.hostnames[]` entry. Use the actual route kind: a **TLSRoute hostname** is an SNI pattern, not an HTTP authority constraint. |
| **Effective hostname** | A hostname after route/listener hostname intersection. Distinguish it from the route's configured hostname when that difference matters. |
| **Client SNI** | The server name sent in a TLS ClientHello, a connection-level input. |
| **SNI match / SNI pattern** | Filter-chain selection by server name / a configured `FilterChainMatch.server_names[]` entry. The IR calls these `SniDomains`. |
| **HTTP authority** | The request-level input: HTTP/1 `Host` or HTTP/2/3 `:authority`. It need not equal the connection's SNI. |
| **Virtual-host domain** | A configured Envoy `VirtualHost.domains[]` pattern used to select a virtual host by HTTP authority. The corresponding IR field is `ir.VirtualHost.Hostname`. |
| **HTTP route match** | Request matching within a selected virtual host, such as path, method, or headers. Not a synonym for SNI matching or virtual-host selection. |

“Filter chain” and “virtual host” can remain unqualified when clearly discussing
Envoy behavior. Say **IR filter chain** or **IR virtual host** when the distinction
from emitted xDS matters. An exact code identifier does not need another qualifier.

## Keep the stages separate

- **During translation:** attach routes to Gateway listeners, intersect hostnames,
  apply Gateway listener isolation, and generate IR/xDS. “Owning Gateway listener”
  means the listener selected by the translator's isolation rules, not an Envoy
  runtime object or Kubernetes `ownerReference`.
- **For a TLS connection:** Envoy uses client SNI as one of the filter-chain match
  criteria. Say “SNI selects the filter chain” only when the other criteria are
  understood; SNI is not the only possible criterion.
- **For an HTTP request:** HTTP authority selects a virtual host; request criteria
  then select an HTTP route within it. TLS passthrough does not perform this HTTP
  selection.

Do not imply that SNI selects an HTTP route, that authority selects a TLS filter
chain, or that a Gateway listener and an Envoy listener are interchangeable.
Shared hostname-index code does not make these matching stages the same.

## TLS, precedence, and failure wording

- **HTTPS termination versus TLS passthrough.** Do not describe a mixed HTTPS/TLS
  port as uniformly “SNI, then authority.” An HTTPS filter chain terminates TLS
  and processes HTTP; a TLS-passthrough filter chain forwards the encrypted stream
  without selecting an HTTP virtual host. Specify the TLS mode when relevant;
  “TLS listener” alone does not mean “HTTPS listener.”
- **Owning listener versus winning route.** Gateway listener isolation selects
  the owning Gateway listener; route precedence selects a winning route within
  it. Attachment to the owning listener does not prove a route wins or serves
  traffic. Distinguish the route resource from a particular `parentRef` attachment
  when describing conflicts or status.
- **Duplicate versus overlapping SNI patterns.** `a.example.com` and
  `*.example.com` overlap but are not duplicates; exact/wildcard precedence can
  resolve that overlap. Use “duplicate SNI pattern” for the same configured
  `server_names` entry, and identify the conflicting filter chains and other
  relevant match criteria. Do not imply that all pattern overlap is invalid.
- **Unrestricted versus absent SNI.** A Gateway listener without a configured
  hostname is not the same thing as a client sending no SNI. An Envoy filter chain
  with omitted/empty `server_names` has no SNI constraint, not a “no-SNI-only”
  constraint. Name the actual representation when empty values matter; do not
  substitute `*` for an omitted SNI constraint.
- **Translation, status, and runtime are separate facts.** Prefer “translated to
  IR,” “included in generated xDS,” “reports `Programmed=False`,” or “Envoy accepted
  the xDS update” over an unqualified “programmed.” For conditions, identify the
  resource, listener or route-parent entry, condition type, and reason as needed.
  A route reporting a conflict for some SNI patterns can still serve others;
  describe partial and total loss separately.
- **Name the failure and its scope.** Distinguish “Envoy rejects the xDS Listener
  update,” “the translator omits the filter chain,” “Envoy closes the connection,”
  and “the HTTP request receives 421.” A **421 Misdirected Request response is not
  a redirect**: a client may retry on a new connection, but do not promise every
  client does. For fallback, name the less-specific filter chain selected and
  the security configuration it would use. Distinguish the **server certificate**
  from the **client CA trust bundle** used for client-certificate validation.

## Be precise without becoming wordy

1. **Qualify at boundaries.** Use “Gateway listener” and “Envoy listener” whenever
   both layers appear. Bare “listener” is fine within a clearly single-layer
   paragraph or comment; requalify when switching layers. Titles, release notes,
   and separate comments must make sense without an earlier glossary.
2. **Replace vague verbs.** Prefer “selects the filter chain,” “selects the virtual
   host,” “inherits the Gateway listener's policies,” or “attributes status to the
   Gateway listener” over “matches,” “belongs to,” or “reports to” without an object.
3. **Identify configured patterns versus traffic values.** Use “SNI pattern” versus
   “client SNI,” and “virtual-host domain” versus “HTTP authority.” The same string
   can occur at multiple stages without having the same role.
4. **Do not call every hostname a route match.** Name `HTTPRoute` hostname
   intersection, virtual-host domain matching, or SNI matching as appropriate.
   Reserve “HTTP route match” for that stage, unless citing an exact API field.
5. **Scope claims.** “Plain-HTTP Gateway listeners sharing a port use one Envoy
   filter chain” describes this translation path; “listeners share a filter chain”
   obscures both the layer and protocol. Verify the mapping in the code at hand.
6. **Keep identifiers literal, explain their role.** Do not rewrite an API field
   or existing symbol into invented terminology. For new local names at layer
   boundaries, prefer `gatewayListener`, `envoyListener`, `effectiveHostname`,
   `sniPattern`, `authority`, or `vhostDomain` to an ambiguous `listener` or `host`.
   This is not a requirement to rename unrelated existing code.

## Example: an HTTP listener-isolation PR

Instead of:

> The HTTP listeners of a port share one filter chain, and each hostname belongs
> to the listener with the most specific hostname that covers it.

Write:

> Plain-HTTP Gateway listeners sharing a port use one Envoy filter chain. The
> translator assigns each virtual host to the most-specific matching Gateway
> listener for policy inheritance and status attribution.

For the bug description:

> The old lookup compared hostname lengths, so `a.example.com` tied with
> `*.example.com`. If the wildcard Gateway listener appeared first, the IR virtual
> host for `a.example.com` inherited its policies and used it as its status parent.
> The hostname index now selects the exact Gateway listener regardless of order.

For a comment crossing the TLS/HTTP boundary:

```go
// SNI selects the Envoy filter chain; HTTP authority selects a virtual host
// within it. Exclude effective hostnames owned by a more-specific Gateway
// listener so connection reuse cannot bypass Gateway listener isolation.
```

## Example: a mixed HTTPS/TLS isolation PR

Instead of:

> The HTTPS and TLS listeners of a port share one Envoy listener. SNI picks the
> filter chain, then the request authority picks the virtual host.

Write:

> HTTPS and TLS Gateway listeners sharing a port use one Envoy listener. Client
> SNI selects a filter chain. In an HTTPS chain, HTTP authority then selects a
> virtual host; a TLS-passthrough chain forwards the encrypted stream instead.

Instead of saying unavailable hostnames are “refused or redirected,” separate the
two outcomes:

> Where a less-specific chain would otherwise accept connections for a reserved
> hostname, the translator adds a rejecting Envoy filter chain. Separately, an
> HTTPS chain returns 421 for HTTP authorities reserved for more-specific Gateway
> listeners, so clients can retry on a new connection.

When explaining the resolver, distinguish its two decisions:

> Gateway listener isolation reserves each hostname for its most-specific
> matching Gateway listener, even if that listener has no usable filter chain.
> Route precedence then resolves competing routes within that Gateway listener.

## AI author self-check

Before submitting, read the title, summary, release note, and each new comment
independently. For every overloaded noun (`listener`, `route`, `host`, `hostname`,
`match`, `owner`), check that a reviewer can identify:

- **Layer:** Gateway API, IR, or Envoy?
- **Stage:** translation, connection selection, or HTTP request selection?
- **Role:** configured pattern, client value, or generated object?
- **Scope, when relevant:** which route attachment or listener status, and which
  failure (translation omission, xDS rejection, connection close, or HTTP response)?

If not, replace the noun with the shortest precise term above. Do not append a
glossary to every PR or repeat protocol background the change does not need.

## References

- [Gateway API Listener hostname rules](https://github.com/kubernetes-sigs/gateway-api/blob/v1.7.0/apis/v1/gateway_types.go)
- [HTTPRoute hostname rules](https://github.com/kubernetes-sigs/gateway-api/blob/v1.7.0/apis/v1/httproute_types.go)
- [TLSRoute hostname rules](https://github.com/kubernetes-sigs/gateway-api/blob/v1.7.0/apis/v1/tlsroute_types.go)
- [Envoy filter-chain matching](https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/listener/v3/listener_components.proto#config-listener-v3-filterchainmatch)
- Local mappings: [`SniDomains` → `server_names`](../../pkg/kgateway/translator/irtranslator/fc.go)
  and [`ir.VirtualHost.Hostname` → `domains`](../../pkg/kgateway/translator/irtranslator/route.go).
