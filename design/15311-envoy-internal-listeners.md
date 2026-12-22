# EP-15311: Envoy Internal Listeners

Status: Provisional

- Issue: [#15311](https://github.com/kgateway-dev/kgateway/issues/15311)
- Originating PR: [#13915](https://github.com/kgateway-dev/kgateway/pull/13915)
- Design request: [PR review](https://github.com/kgateway-dev/kgateway/pull/13915#pullrequestreview-4298533326)
- Related: [EP-14184: Shared Base Clusters](14184-shared-base-per-client-cluster-overlays.md),
  [EP-14789: HTTP CONNECT Tunnels](14789-http-connect-tunnels.md)

## Summary

Let an HTTPRoute forward to another HTTP listener in the same Envoy process, so
a request can pass through several internal listeners, each with its own
routes, without a network round trip. The design question is how a listener is
declared internal, who owns that declaration, and how it reaches both
deployment and translation before listeners are reduced to Service ports or
merged into Envoy listeners.

Declare the listener with `protocol: kgateway.dev/InternalHTTP`, an
implementation-defined Gateway API protocol. Internal is a per-port property:
every accepted listener on that port is internal, comes from one namespace, and
shares one Envoy internal listener. The port is only a label, not a network
port. A Backend targets the internal listener by resource reference.

## Background

An Envoy [internal listener](https://www.envoyproxy.io/docs/envoy/latest/configuration/other_features/internal_listener)
has no bind address. A cluster reaches it through an `envoy_internal_address`
endpoint naming the listener, and the proxy needs the
`envoy.bootstrap.internal_listener` bootstrap extension. It behaves as a TCP
listener with ordinary filter chains; connections are in-process streams, so
there is no UDP variant. See the
[listener API](https://www.envoyproxy.io/docs/envoy/latest/api-v3/config/listener/v3/listener.proto#envoy-v3-api-field-config-listener-v3-listener-internal-listener).

PR #13915 proposed a GatewayParameters bootstrap toggle, a ListenerPolicy
setting that marks the translated listener internal, and a Backend with
`listenerPort` whose cluster targets `listener~<port>`. Its review asked whether
internal listeners should appear in the Gateway Service, whether a policy should
control exposure in a shared Gateway, and what happens when internal and network
listeners share a port. It requested a design document, which this EP provides.

agentgateway shipped the equivalent for its data plane in
[#2326](https://github.com/agentgateway/agentgateway/pull/2326) and
[#2380](https://github.com/agentgateway/agentgateway/pull/2380). The
`agentgateway.dev/internal-ports` annotation marks an object's own listener
ports as internal binds: no socket, no Service or container port. Its only
consumer is CONNECT re-entry; there is no route-level consumer. That design
informs the per-port semantics here and the annotation alternative below.

## Motivation

PR #13915 describes two use cases. A route forwards to an internal listener
that returns a DirectResponse, which creates an upstream cluster hop on which
upstream metrics can be recorded. Or many routes forward to a reusable
internal listener with its own routes and filters. Unlike delegation, the
request traverses a second listener's pipeline at runtime, so filters, access
logs, retries, and timeouts apply at each listener.

Why this is a design problem rather than a translation change:

- **Deployment and translation are separate projections.** The
  [Gateway collections](../pkg/krtcollections/policy.go) build a port set for
  the deployer and a translation IR independently;
  [GetPortsValues](../pkg/deployer/values_helpers.go) turns the port set into
  Service ports. Marking the final Envoy listener internal does not remove its
  Service port, and removing the port alone leaves the socket reachable through
  the Pod address.
- **Envoy listeners are per port.** The
  [listener translator](../pkg/kgateway/translator/listener/gateway_listener_translator.go)
  merges Gateway API listeners on one port into `listener~<port>`. Whether a
  port binds a socket is therefore decided per port, before merging.
- **A bare port is an ambiguous target.** `listenerPort` names an Envoy
  listener without proving it exists, is internal, or belongs to the consuming
  Gateway. Clusters are shared across Gateways
  ([EP-14184](14184-shared-base-per-client-cluster-overlays.md)), so those
  checks must run during each Gateway's translation.

## Goals

- HTTPRoute chaining through an internal listener in the same Envoy.
- Internal listeners never bind a socket or appear in the generated Service.
- An explicit owner for exposure and predictable update semantics.
- Unambiguous Backend targets, with errors reported on the responsible resource.
- Reachability of the internal hop governed only by configuration references.
- One declaration that works on Gateway listeners and ListenerSets.
- Shared resolution for deployment and translation across resource types.

## Non-Goals

- Forwarding to a listener in another Gateway or Envoy process.
- Protocols other than HTTP on internal listeners, CONNECT tunneling, and
  filter-state propagation. Envoy's
  [internal upstream transport](https://www.envoyproxy.io/docs/envoy/latest/configuration/other_features/internal_listener#internal-upstream-transport)
  can support a later extension.
- Changes to network listener behavior or route delegation.

## Implementation Details

### Configuration

A public listener on 8080 and an internal listener on 24781, each with a route.
The chain is `public HTTPRoute -> Backend -> stage HTTPRoute -> app`. Port
24781 is an arbitrary label that has no actual meaning and only exists due to
the CRD requirement. Only 8080 binds a socket and gets a Service port.

```yaml
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata: {name: edge, namespace: default}
spec:
  gatewayClassName: kgateway
  listeners:
  - name: public
    protocol: HTTP
    port: 8080
  - name: stage
    protocol: kgateway.dev/InternalHTTP
    port: 24781
---
apiVersion: gateway.kgateway.dev/v1alpha1
kind: Backend
metadata: {name: stage, namespace: default}
spec:
  internalListener:
    listenerRef:
      group: gateway.networking.k8s.io
      kind: Gateway
      name: edge
      sectionName: stage
---
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: public, namespace: default}
spec:
  parentRefs:
  - name: edge
    sectionName: public
  hostnames: [example.com]
  rules:
  - backendRefs:
    - group: gateway.kgateway.dev
      kind: Backend
      name: stage
---
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata: {name: stage, namespace: default}
spec:
  parentRefs:
  - name: edge
    sectionName: stage
  hostnames: [example.com]
  rules:
  - backendRefs:
    - name: app
      port: 8080
```

The same value works on a ListenerSet entry once the Gateway permits attachment
through `spec.allowedListeners`. The Backend `listenerRef` and the `stage`
route's `parentRefs` then name the ListenerSet by group, kind, name, and
section.

```yaml
apiVersion: gateway.networking.k8s.io/v1
kind: ListenerSet
metadata: {name: stages, namespace: default}
spec:
  parentRef: {name: edge}
  listeners:
  - name: stage
    protocol: kgateway.dev/InternalHTTP
    port: 24781
```

`listenerRef` carries `group`, `kind`, `name`, `sectionName`, and an optional
`namespace` defaulting to the Backend's. The bootstrap extension is always on
with Envoy's default buffer size; there is no user-facing knob.

### Code path

```mermaid
flowchart LR
  L["Listener<br/>protocol: InternalHTTP"] --> M["Per-port resolution<br/>winner fixes the mode"]
  M --> T["Translator<br/>one internal Envoy listener per port"]
  R["HTTPRoute"] --> B["Backend<br/>listenerRef"]
  B --> K["Cluster to listener~namespace~port"]
  B --> V["Checks during Gateway translation<br/>exists, internal, same Gateway, grant"]
  T --> V
```

Internal is decided per port by one shared helper that the deployer and
translator projections both call on the same attached listeners, so both see
the same answer. The Backend yields a cluster; its reference is checked
against the translated listeners during Gateway translation.

### Policies at each hop

A policy that targets the whole Gateway attaches to every listener, internal
ones included, so it runs at each hop of a chained request. This is the
default so that an internal listener enforces its own policies however a
request reaches it.

Running a policy twice could have side effects:

| Policy | Effect on a chained request |
|---|---|
| JWT | 401 at the internal listener unless `forwardToken` is set |
| External auth | Auth service called twice |
| Global rate limit | Counted twice, so the effective limit halves |
| Retries | Outer attempts multiply inner attempts |
| Header modifiers | Applied twice, so appended values duplicate |
| Early header modifier | Can remove or replace headers the entry listener set |

To run a TrafficPolicy at one hop, target that listener with `sectionName` or
target its routes; both work on Gateway and ListenerSet listeners. To scope a
ListenerPolicy to one hop, use a `perPort` entry for that listener's port,
which replaces that policy's `default` there. A ListenerPolicy `sectionName`
applies no settings to an HTTP listener, and InternalHTTP listeners are the
same.

### The InternalHTTP protocol

Gateway API reserves unprefixed protocol names and allows
implementation-defined, domain-prefixed values through
[ProtocolType](https://github.com/kubernetes-sigs/gateway-api/blob/v1.7.0/apis/v1/gateway_types.go#L591).
The CRD pattern requires an alphanumeric suffix, hence `InternalHTTP` without a
hyphen. The value is valid on Gateway listeners and ListenerSet entries. No
Gateway API CRD changes.

- Supported route kinds are HTTPRoute and GRPCRoute, as for HTTP. gRPC crosses
  the hop, which is always HTTP/2; see [Hop protocol](#hop-protocol).
- TLS is rejected. No use case has asked for it; it can be added later as
  another protocol value such as `InternalTLS` if requested. kgateway reports
  `Accepted=False` with reason `Invalid`.
- Hostname is allowed and behaves as for HTTP.
- Port is required by the schema and keeps its range and reserved-port checks.
  It is the grouping key below and reserves no network port.
- Gateway API fields the CRD gates to literal `HTTP` or `HTTPS`, such as the
  experimental listener `filters`, cannot be set. kgateway policies attach as
  for HTTP; see [Policies at each hop](#policies-at-each-hop).

### Per-port exclusivity

A port is internal when its winning listener is InternalHTTP. The winner is
chosen by the precedence the validator already uses: Gateway listeners first,
then ListenerSets by creation time and namespace/name.

- InternalHTTP conflicts with every network protocol on the same port. The
  lower-precedence listener is rejected with `ProtocolConflict`, as HTTP and
  TCP conflict today. A tenant therefore cannot change the mode of a
  Gateway-owned port in either direction.
- An internal port belongs to the winner's namespace. An InternalHTTP listener
  from another namespace on that port is rejected with the Gateway API reason
  `ListenerConflict`. A Backend authorized for one listener on a port reaches
  every listener on it by Host header, so the namespace that authorizes the
  reference must be the only one behind the port.
- Accepted InternalHTTP listeners on one port merge into one Envoy listener
  named `listener~<namespace>~<port>` with the internal specifier and no
  address. The namespace is the winner's, which the rule above makes unique per
  port. Hostnames become virtual hosts, and hostname uniqueness applies as for
  HTTP.
- The deployer applies the same winner rule per port and omits internal ports.

A public and an internal listener cannot share a port number. The internal port
is basically just a label, not a network port, so pick any free number. The
reason it is needed is that the CRD requires a port to be present. Give each
internal listener its own port: a Backend addresses the port, and if two
internal listeners share it only the Host header tells them apart.

### Backend addressing and validation

`listenerRef` identifies the owning resource and section. Cluster construction
derives only the Envoy name `listener~<namespace>~<port>` from the referenced
listener; the [InitEnvoyBackend hook](../pkg/pluginsdk/ir/gw.go) has no Gateway
context and EP-14184 keeps base clusters client-independent. Existence,
InternalHTTP mode, same-Gateway membership, and reference authorization are
checked for each route `backendRef` during that Gateway's translation.
Failures are reported as `ResolvedRefs=False` on the route's parent status
without invalidating the shared cluster, so a Backend targeting an internal
listener on Gateway A is accepted for A's routes and rejected for B's.

Route-to-Backend and Backend-to-listener references are distinct. A
cross-namespace Backend-to-listener reference needs a ReferenceGrant in the
listener's namespace, which by the port rule above is the namespace of every
listener on that port. Hostname matching on the internal listener still
applies, so the Host header must match or be rewritten.

An internal Backend is valid only as an HTTPRoute or GRPCRoute rule
`backendRef`, including in delegated child routes, where a failure lands on
the child's status. Every other reference rejects it: `ResolvedRefs=False` on
a TCPRoute or TLSRoute, and `Accepted=False` on the policy that uses it for a
GatewayExtension backend or an access-log or tracing sink. A RequestMirror to
it is not programmed and reports `ResolvedRefs=False`, which a mirror does
not report today. PriorityGroups members and tunnel proxies already accept
only Static Backends.

### Hop protocol

The hop from a route into an internal listener always uses HTTP/2, so gRPC
crosses it with its trailers. kgateway generates both ends, so there is no
`appProtocol` to set. From the internal listener to the final backend, the
protocol still comes from that backend's `appProtocol`.

WebSocket also crosses the hop, and the upgrade stays opt-in at both hops. An
internal Backend has no `appProtocol`, so the entry hop enables it with
TrafficPolicy `httpUpgrade` or ListenerPolicy `upgradeConfig`. Requests to an
internal Backend share an HTTP/2 connection, so kgateway sets `allow_connect`
and `stream_error_on_invalid_http_message` on the internal listener, and a
policy cannot clear them: a WebSocket upgrade or an invalid request then
cannot reset the other requests.

Each chained request runs a second listener's pipeline on the same worker
thread, with no socket, and the hop connection buffers up to 1 MiB per
direction. Stats appear under
`listener.envoy_internal_listener~<namespace>~<port>.` and the Backend's
`cluster.<name>.`.

### Route attachment

A parentRef with `sectionName` or `port` attaches as today. A port-only
parentRef on an internal port is explicit, since every listener there is
internal. A parentRef with neither skips internal listeners, so a broad public
route does not attach to its own destination. `NoMatchingParent` is reported as
usual when nothing matches.

### Deployer

Classify listeners before reducing them to ports at every site that does so:
the direct Gateway loop and the ListenerSet loop in
[GatewaysForDeployerTransformationFunc](../pkg/krtcollections/policy.go), the
startup fallback [GatewayIRFrom](../pkg/deployer/gateway_getter.go), the
[listener validator](../pkg/kgateway/translator/listener/validation.go), and
any replacement installed through
[WithGatewayForDeployerTransformationFunc](../pkg/krtcollections/option.go).
Skipping internal entries is not enough: a lower-precedence HTTP listener on an
internal port would still contribute the port. One shared helper walks all
contributors in precedence order, lets the first listener on each port fix its
mode, and returns the network ports. Every site calls it instead of inserting
ports itself.

A Gateway with no network listener, own or attached, reports `Programmed=False`
with reason `Invalid`. If that leaves the Service without ports, which
Kubernetes rejects, nothing is deployed: a proxy and Service that already
exist are neither removed nor updated, as for a Gateway with no valid port
today. Evaluate this once attached sets are available, not on a startup cache
miss.

Explicit GatewayParameters Service ports are unchanged, so a Gateway with any
is still deployed, with those ports only. Listing an internal port there
produces a dead Service port, as any unused explicit port does today.

### Translator and reporting

- `getSupportedRouteKindsForListener`, `AppendListener`, and
  `defaultAllowedRouteKinds` gain an InternalHTTP case; merging emits the
  internal listener.
- Deployment and xDS converge independently, so no atomic mode switch is
  promised. Add a new internal listener and move references rather than
  flipping a live one.
- A BackendConfigPolicy that sets active health checks on an internal Backend
  is rejected on policy and Backend status. Health checkers run on Envoy's main
  thread, which [cannot connect](https://github.com/envoyproxy/envoy/blob/v1.40.2/source/extensions/bootstrap/internal_listener/client_connection_factory.cc)
  to internal listeners; this is the constraint that made EP-14789 use a Unix
  socket. Other socket-level settings, such as `upstreamProxyProtocol` and
  `tls`, are validated for compatibility.
- For cycle detection, a route attached to an internal listener is rejected on
  that parent status when its rules, including through delegation, reference a
  Backend that leads back to that listener, directly or through other internal
  listeners.

### xDS publication

Internal listeners use the existing
[xDS delivery pipeline](../devel/architecture/xds-scoping.md). Scoping already
retains the clusters both the public and internal routes name, since the
internal listener and its routes are ordinary Gateway resources. A consistency
check should be added that verifies a referenced internal Backend names a
listener in the same snapshot. Existing update behavior applies: if kgateway
holds back an update, a new internal listener can be published before its
routes, which follow when the hold ends.

### Security

An internal listener is a listener without a network port: it never binds a
socket or appears in a Service. Everything that secures a network listener,
such as authentication, authorization, and rate limits, applies to it
unchanged. Gateway-wide policies attach to it by default, so it does not rely
on the entry listener; see [Policies at each hop](#policies-at-each-hop). What
differs is how a request gets there.

- **Access is by reference only.** With no socket, NetworkPolicy and firewalls
  neither protect the hop nor see it. A request reaches an internal listener
  only through a Backend whose reference passed the checks in
  [Backend addressing and validation](#backend-addressing-and-validation).
  References other than a route rule `backendRef` reject this Backend type,
  as described there. Generated listener names are not secrets, and
  permission to attach a ListenerSet grants nothing about invoking it.
- **Client identity comes from the entry listener.** The internal listener's
  `use_remote_address` is set to false, where network listeners set it to
  true. Its peer is the proxy itself, so it takes the client address, request
  ID, and `x-forwarded-proto` from the headers the entry listener set, which
  are trusted because only the same proxy can connect. The client address is
  the one the entry listener determined, sent in a header that kgateway sets
  on the hop and the internal listener removes. ListenerPolicy settings
  `useRemoteAddress`, `xffNumTrustedHops`, `skipXFFAppend`, and
  `xffTrustedCIDRs` are ignored on an internal listener, and the
  `proxyProtocol` listener filter is never added there. A `perPort` entry for
  an internal listener's port that sets any of them is reported on the
  ListenerPolicy's status, and the policy stays accepted. A ListenerPolicy
  early header modifier runs before the address is read and can replace or
  remove that header, as it can any header the entry listener set.
- **Only the proxy writes requests on the hop.** CONNECT termination is not
  applied on a route to an internal Backend, because the internal listener
  would then receive requests directly from the client, an untrusted source.
  A rule that matches `CONNECT` there is rejected on the route's parent status.

Envoy rates the internal listener extension stable and robust to untrusted
downstream and upstream traffic.

### Other implementations

The value fails closed. A controller that does not recognize it sets
`Accepted=False` with `UnsupportedProtocol` and programs no listener. No change
in another controller is required.

### Bootstrap

`envoy.bootstrap.internal_listener` will be enabled by default in the managed
bootstrap. The
[extension](https://www.envoyproxy.io/docs/envoy/latest/api-v3/extensions/bootstrap/internal_listener/v3/internal_listener.proto)
creates no endpoint until an internal listener exists. Existing proxies need one
rollout to adopt the bootstrap; later listener changes are ordinary xDS.
Self-managed proxies must supply the extension.

### Test Plan

- Protocol on Gateway and ListenerSet: supported kinds, TLS rejection, reserved
  port, and unsupported-value status.
- Exclusivity: internal and network listeners on one port resolved by precedence
  in both directions; a second namespace on an internal port rejected; two
  internal listeners on one port merge; hostname conflicts among them; a port
  handed from one namespace to another renames the Envoy listener and the old
  Backend's cluster no longer resolves.
- Deployer: internal ports absent from Service ports in normal and fallback
  paths, including a lower-precedence network listener on an internal port; a
  denied older InternalHTTP set does not suppress the Service port of an
  allowed HTTP listener; all-internal Gateway reports `Programmed=False` and
  renders no Service.
- Backend: accepted on the owning Gateway and `ResolvedRefs=False` elsewhere;
  missing or non-internal target; cross-namespace reference without a grant;
  health-check rejection; cycle rejection.
- Attachment: bare parentRef skips internal listeners; section and port refs
  attach.
- Policies: a Gateway-wide policy applies at both hops; a policy scoped by
  `sectionName` applies at one.
- E2E through the existing framework: forwarding through the internal
  listener, the upstream metric on the internal hop, no network entry point,
  and bootstrap with and without internal listeners.

## Alternatives

### Port annotation

The agentgateway model, which produces the same per-port effect with a different
declaration. `kgateway.dev/internal-ports` lists an object's own listener ports
and may be set on a Gateway and on each ListenerSet. A malformed or foreign port
rejects the whole annotation with `Accepted=False` on that resource. Precedence
resolves disagreement on a port, and the deployer omits internal ports. The
Backend, route attachment, deployer, and translator design above is unchanged.

```yaml
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: edge
  namespace: default
  annotations:
    kgateway.dev/internal-ports: "24781"
spec:
  gatewayClassName: kgateway
  allowedListeners:
    namespaces:
      from: Same
  listeners:
  - name: public
    protocol: HTTP
    port: 8080
  - name: stage
    protocol: HTTP
    port: 24781
---
apiVersion: gateway.networking.k8s.io/v1
kind: ListenerSet
metadata:
  name: stages
  namespace: default
  annotations:
    kgateway.dev/internal-ports: "60313"
spec:
  parentRef: {name: edge}
  listeners:
  - name: stage2
    protocol: HTTP
    port: 60313
```

Compared with the protocol:

- Consistency with agentgateway is the main benefit. It is only fully realized
  if both projects honor the same key with the same semantics, so a Gateway
  manifest is portable between classes. A kgateway-only key gives the same
  style without portability.
- The listener keeps `protocol: HTTP`, so tooling and HTTP-only standard
  features are unaffected.
- The declaration is an untyped string in metadata, and errors surface on the
  resource rather than the listener.
- It fails open on an unaware controller, which sees `protocol: HTTP` and
  programs a public listener.
- A variant where only the Gateway lists ports, applying to every contributor
  on them, gives the Gateway owner approval of each internal port at the cost
  of tenant self-service.

Choose this if portability with agentgateway is a requirement, and then share
the key.

### Other approaches

- **Gateway annotation listing internal ListenerSets.** Gives the Gateway owner
  approval, but makes internal a per-listener property that needs its own
  Envoy identity when a port is shared with a public listener, cannot cover
  listeners on the Gateway itself, forces a ListenerSet for single-team use,
  and needs defined parse-failure semantics.
- **Protocol without per-port exclusivity.** Each internal listener gets an
  Envoy name derived from owner and section, is partitioned out before conflict
  checks, and needs extra parentRef rules. It lets a public and an internal
  listener share a port number, which has no user value because the internal
  port is only a label.
- **GatewayParameters selection.** Typed, but adds indirection, class-level
  sharing problems, and a translation dependency on effective parameters.
- **ListenerPolicy**, as in PR #13915. Policy attachment and deletion change
  network exposure, and a per-port policy cannot address Service ports or
  undo merging without the same early resolution proposed here.
- **Infer from Backend references or synthesize listeners.** Backend authors
  would change another resource's reachability. EP-14789's synthesis is
  narrower and uses a Unix socket for main-thread clients.
- **Route backendRef to the Gateway with a port**, such as `kind: Gateway,
  name: edge, port: 24781`, with no Backend object. Fewer resources, but it
  must also accept ListenerSets, which is `listenerRef` repeated in every
  route. Every route learns a new backend kind, and routes change when the
  listener moves. A Backend names the destination once, as the other Backend
  types do.

## Open Questions

- Gateway-owner approval of tenant-declared internal listeners. Options are a
  GatewayParameters setting restricting internal declarations, an admission
  policy on the protocol value, or the Gateway-only port list.
