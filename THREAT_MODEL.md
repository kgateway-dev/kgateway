# Threat Model

This document provides a threat model for kgateway. This analysis identifies potential security threats, attack vectors, and mitigation strategies to help secure kgateway deployments.

## Audience

This threat model is intended for **deployers and security engineers** responsible for running kgateway.

## Related Documentation

* [Envoy Threat Model](https://www.envoyproxy.io/docs/envoy/latest/intro/arch_overview/security/threat_model) - Essential reading for understanding the dataplane security model

## Potential Attack Surfaces

* Tenant-provided Gateway API resources: Gateways, HTTPRoutes, TCPRoutes, TrafficPolicies, etc.
* Network traffic: HTTP/TCP/UDP/gRPC requests from tenants
* TLS certificates: Untrusted external certs for TLS termination
* Ingress rules: Misconfigured or maliciously crafted rules

## System Trusts

* Kubernetes control plane and RBAC enforcement
* Other cluster controllers (e.g., cert-manager)
* Envoy internals deployed by kgateway
* Operator-applied configuration
* Resource authors, within Gateway API and RBAC boundaries

### Operator Trust

kgateway treats the operator as a trusted party. Operators are the people or automation who install and configure kgateway, for example through Helm values, GatewayClasses, GatewayParameters, GatewayExtensions, or other configuration that shapes the proxy deployments kgateway creates and the external services they call.

Operators decide how kgateway and its managed resources are deployed, including pod and container security settings, service accounts, mounted volumes, the Envoy configuration those resources run with, and the external services (such as ext_authz, ext_proc, and rate limit servers) that GatewayExtensions send request data to. kgateway applies this configuration as given. A configuration that reduces security, such as running a proxy with elevated privileges, is a decision made by the operator and is not considered a vulnerability in kgateway.

Operators are therefore responsible for:

* Limiting who can modify kgateway installation and configuration resources, using Kubernetes RBAC
* Following least-privilege principles when they change defaults
* Reviewing configuration changes before they are applied, for example through GitOps and code review

> "With great power comes great responsibility."
>
> \- Uncle Ben, *Spider-Man*

### Resource Author Trust

Resource authors are the people or automation who create Gateways, ListenerSets, Routes (HTTPRoute, GRPCRoute, TCPRoute, TLSRoute, UDPRoute), and kgateway resources such as TrafficPolicies, DirectResponses, Backends, and BackendConfigPolicies in namespaces they control. GatewayClasses, GatewayParameters, and GatewayExtensions are operator configuration and are covered by [Operator Trust](#operator-trust).

kgateway trusts resource authors within the boundaries set by Kubernetes RBAC and the Gateway API. Inside those boundaries, kgateway applies their configuration as given. A resource author's choices about their own traffic are not considered vulnerabilities in kgateway, for example routing to an external host, disabling authentication on their own route, or using a weak TLS configuration on their own listener.

kgateway enforces the following boundaries. A resource author bypassing any of them is considered a vulnerability in kgateway:

* Listener attachment: a Route attaches to a listener only when the listener's `allowedRoutes` (namespaces and kinds) and hostname matching permit it
* Cross-namespace references: references to Backends, Services, Secrets, or certificates in another namespace require a ReferenceGrant
* Policy scope: policies attach only to resources in their own namespace, through local `targetRefs` or `targetSelectors`
* Tenant isolation: one namespace's resources do not modify, override, or leak another namespace's Routes, policies, or Secrets, except as defined by Gateway API precedence and conflict-resolution rules
* No escalation to operator: resource authors cannot change proxy deployment settings (such as pod security settings, service accounts, or volumes) or the kgateway controller itself

Gateway owners affect the Routes attached to their Gateway by design. A policy that targets a Gateway, such as a TrafficPolicy or ListenerPolicy, applies to every Route attached to it, including Routes from other namespaces. This is expected behavior, not a vulnerability. Route authors choose which Gateway to attach to, and accept the policies of that Gateway's owner. Gateway owners control which Routes can attach, through `allowedRoutes`.

Operators are responsible for:

* Using Kubernetes RBAC to limit who can create Gateways and ListenerSets, separately from who can create Routes
* Keeping `allowedRoutes` on shared listeners as narrow as possible
* Creating ReferenceGrants with care, since each one widens cross-namespace access
* Using dedicated Gateways for tenants that do not trust each other

## Key Assets at Risk

* Traffic routing control: Compromise could allow intercepting/misrouting requests
* TLS keys/certificates: Exposure enables Man-in-the-Middle (MITM) attacks
* Gateway/route configuration: Could influence routing, auth, or rate limiting
* Dataplane state: Metrics or cached routes affecting traffic handling

## Threats & Potential Impacts

* Unauthorized route modification → bypass policies, intercept traffic
* Denial-of-Service (DoS) → overload kgateway controller or dataplane
* TLS key compromise → Man-in-the-Middle (MITM) attacks
* Misuse of request auth/RBAC → unauthorized access
* Data exfiltration via misconfigured routes → leak tenant/cluster data

## Mitigations

* RBAC & namespace isolation: Enforce fine-grained permissions
* Gateway API validations: Schema checks, allowed fields, limits
* Rate limiting / circuit breakers: Prevent DoS
* TLS management: Use PKI best practices, cert-manager, rotate keys
* Logging & observability: Detect anomalous behavior
* Deployment best practices: Dedicated gateways per tenant, GitOps, CI/CD security checks, latest images, Pod Security Admission
* Supply chain security: SLSA, Sigstore, SBOM, VEX verification