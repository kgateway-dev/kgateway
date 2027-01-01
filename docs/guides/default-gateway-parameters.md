# Default GatewayParameters

When you create a Gateway, kgateway provisions an Envoy proxy for it: a
Deployment, a Service and a ServiceAccount. A `GatewayParameters` resource
(`gateway.kgateway.dev/v1alpha1`) controls how that proxy is deployed. You
don't need to create one: kgateway starts from a built-in set of defaults and
applies any `GatewayParameters` you reference on top of them.

This page lists those defaults and shows how to override them.

## How the effective parameters are built

kgateway builds the parameters for a Gateway in three layers. Each layer
overrides the fields it sets and keeps the rest from the layer before it.

1. **Built-in defaults**, listed [below](#the-defaults). They are not stored in
   the cluster, so `kubectl get gatewayparameters` does not show them.
2. **GatewayClass parameters**, from the GatewayClass's `spec.parametersRef`.
   They apply to every Gateway of that class. The reference must set
   `namespace`. For the `kgateway` GatewayClass that the Helm chart manages,
   set the reference through the `gatewayClassParametersRefs` Helm value
   (see [Override for all Gateways of a class](#override-for-all-gateways-of-a-class)).
3. **Gateway parameters**, from the Gateway's
   `spec.infrastructure.parametersRef`. They apply to that Gateway only. The
   `GatewayParameters` must be in the same namespace as the Gateway, and the
   reference must set `group: gateway.kgateway.dev` and
   `kind: GatewayParameters`.

If either referenced `GatewayParameters` does not exist, kgateway does not
provision or update the proxy for the Gateway.

If the winning `GatewayParameters` sets `spec.selfManaged`, kgateway does not
provision a proxy at all, and none of the defaults on this page apply.

## The defaults

This is the built-in `GatewayParameters`, written out as if it were a resource
in the cluster:

<!-- default-gatewayparameters:begin -->
```yaml
apiVersion: gateway.kgateway.dev/v1alpha1
kind: GatewayParameters
spec:
  kube:
    service:
      type: LoadBalancer
    podTemplate:
      terminationGracePeriodSeconds: 60
      gracefulShutdown:
        enabled: true
        sleepTimeSeconds: 10
      readinessProbe:
        httpGet:
          path: /ready
          port: 8082
        initialDelaySeconds: 0
        periodSeconds: 10
      startupProbe:
        httpGet:
          path: /ready
          port: 8082
        initialDelaySeconds: 0
        periodSeconds: 1
        timeoutSeconds: 2
        failureThreshold: 60
        successThreshold: 1
    envoyContainer:
      bootstrap:
        logLevel: info
        dnsResolver:
          udpMaxQueries: 100
      image:
        registry: cr.kgateway.dev/kgateway-dev
        repository: envoy-wrapper
        tag: <image.tag>
        pullPolicy: IfNotPresent
      securityContext:
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        runAsNonRoot: true
        runAsUser: 10101
        capabilities:
          drop:
          - ALL
    stats:
      enabled: true
      routePrefixRewrite: /stats/prometheus?usedonly
      enableStatsRoute: true
      statsRoutePrefixRewrite: /stats
    sdsContainer:
      image:
        registry: cr.kgateway.dev/kgateway-dev
        repository: sds
        tag: <image.tag>
        pullPolicy: IfNotPresent
      bootstrap:
        logLevel: info
    istio:
      istioProxyContainer:
        image:
          registry: docker.io/istio
          repository: proxyv2
          tag: 1.32.0
          pullPolicy: IfNotPresent
        logLevel: warning
        istioDiscoveryAddress: istiod.istio-system.svc:15012
        istioMetaMeshId: cluster.local
        istioMetaClusterId: Kubernetes
```
<!-- default-gatewayparameters:end -->

The image `registry`, `tag` and `pullPolicy` of the Envoy and SDS containers,
and the `pullPolicy` of the Istio proxy container, come from the kgateway Helm
chart's `image.registry`, `image.tag` and `image.pullPolicy` values. The values
shown are the chart's defaults; `<image.tag>` is the chart's `appVersion`
unless `image.tag` is set.

What some of these values mean for the proxy:

| Field | Effect |
| --- | --- |
| `service.type: LoadBalancer` | The proxy's Service gets an external address from the cluster's load balancer. |
| `gracefulShutdown`, `terminationGracePeriodSeconds` | On shutdown, the proxy keeps serving for 10 seconds while it is removed from endpoints, and Kubernetes waits up to 60 seconds before killing it. |
| `readinessProbe`, `startupProbe` | Both check Envoy's `/ready` endpoint on port 8082. The startup probe allows up to 60 seconds for Envoy to become ready. No liveness probe is set. |
| `envoyContainer.securityContext` | Envoy runs as non-root user 10101 with a read-only root filesystem, no privilege escalation and all Linux capabilities dropped. |
| `dnsResolver.udpMaxQueries: 100` | Envoy's DNS resolver allows at most 100 concurrent UDP queries. |
| `stats` | Envoy serves Prometheus metrics (only stats that have been used) and exposes a stats route at `/stats`. |
| `sdsContainer`, `istio.istioProxyContainer` | Used only for Istio automatic mTLS. These two sidecars are added to the proxy pod only when the controller runs with `KGW_ENABLE_ISTIO_AUTO_MTLS=true` (set it through the Helm value `controller.extraEnv`). |

Fields not listed, such as `deployment.replicas`, resources, node selectors and
tolerations, have no kgateway default; Kubernetes applies its own.

### Values that depend on the Gateway

- **Privileged ports.** If the Gateway has a listener on a port below 1024,
  kgateway adds the sysctl `net.ipv4.ip_unprivileged_port_start=0` to the pod
  security context so that the non-root Envoy can bind to it.
- **`omitDefaultSecurityContext`.** If `spec.kube.omitDefaultSecurityContext`
  is `true` in the GatewayClass or Gateway parameters, kgateway leaves out the
  default Envoy container `securityContext` and does not add the
  privileged-port sysctl. Use this on platforms that assign their own security
  context, such as OpenShift. Any `securityContext` you set yourself is still
  applied.

## How overrides merge

A `GatewayParameters` you reference only needs the fields you want to change.
kgateway merges it into the layer below like this:

- **Scalar fields** (strings, numbers, booleans) you set replace the lower
  layer's value. Fields you leave out keep it.
- **Objects** (such as `podTemplate` or `envoyContainer.bootstrap`) merge
  field by field.
- **Maps** (such as `extraLabels`, `nodeSelector`, resource `requests` and
  `limits`, and `componentLogLevels`) merge key by key; your value wins for a
  key in both.
- **Most lists** (such as `tolerations`, `imagePullSecrets`, `env`,
  `extraVolumes`, Service `ports` and `capabilities.add`/`drop`) are
  **appended** to the lower
  layer's list. An empty list (`[]`) clears the list instead.
  For example, setting `capabilities.drop: [NET_RAW]` produces
  `drop: [ALL, NET_RAW]`; to remove the default `ALL`, set `drop: []`.
- **Some lists replace** the lower layer's list: Service
  `loadBalancerSourceRanges` and `ipFamilies`, and probe `exec.command`.
- **`podTemplate.securityContext.sysctls`** merge by sysctl name; your value
  wins for a name in both.

## Override for one Gateway

Create a `GatewayParameters` in the Gateway's namespace with only the fields to
change, and reference it from the Gateway. This one makes the proxy's Service
internal to the cluster and raises Envoy's log level:

```yaml
apiVersion: gateway.kgateway.dev/v1alpha1
kind: GatewayParameters
metadata:
  name: internal-gateway
  namespace: apps
spec:
  kube:
    service:
      type: ClusterIP
    envoyContainer:
      bootstrap:
        logLevel: debug
---
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: internal
  namespace: apps
spec:
  gatewayClassName: kgateway
  infrastructure:
    parametersRef:
      group: gateway.kgateway.dev
      kind: GatewayParameters
      name: internal-gateway
  listeners:
  - name: http
    protocol: HTTP
    port: 8080
```

Every other value, such as the probes, images and security context, keeps its
default.

## Override for all Gateways of a class

To change the defaults for every Gateway of the `kgateway` GatewayClass, create
a `GatewayParameters` and point the GatewayClass at it through Helm:

```yaml
apiVersion: gateway.kgateway.dev/v1alpha1
kind: GatewayParameters
metadata:
  name: shared-gwp
  namespace: kgateway-system
spec:
  kube:
    deployment:
      replicas: 2
    envoyContainer:
      resources:
        requests:
          cpu: 100m
          memory: 128Mi
```

```yaml
# kgateway Helm values
gatewayClassParametersRefs:
  kgateway:
    name: shared-gwp
    namespace: kgateway-system
```

A Gateway of this class that also sets `infrastructure.parametersRef` gets the
built-in defaults, then `shared-gwp`, then its own parameters.
