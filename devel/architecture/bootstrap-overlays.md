# Bootstrap overlays

A `GatewayParameters` can contain a partial Envoy bootstrap in
`spec.kube.envoyContainer.bootstrap.overlay`. The controller merges it into the
bootstrap the Helm chart generates, validates the result with Envoy, and rolls it out
to the Gateway's proxy. xDS translation then validates against the new bootstrap.

This guide follows the bootstrap through the code: from the `GatewayParameters` field
to a running Envoy, then back from the cluster into translation. The design,
[EP-13666](../../design/13666-envoy-bootstrap-config.md), explains why the feature
works this way.

## The big picture

The work falls into two loops, connected by what the deployer writes to the
cluster:

- **Deploy loop (leader only).** The Gateway reconciler renders the proxy objects,
  merges the overlay into the bootstrap, validates it with Envoy, writes it into the
  generated `ConfigMap`, and rolls the pods.
- **Feedback loop (every replica).** KRT reads the validation inputs the deployer wrote
  to the `ConfigMap`. Translation validates routes with them and rejects Gateway
  listeners on the ports the bootstrap listens on. `publishGate` sends a new proxy
  no configuration until a translation has been validated with the bootstrap the
  proxy started with. The proxy reports that bootstrap in its node metadata. This
  applies only when the controller can find the proxy's pod.

```mermaid
flowchart TB
    GWP["GatewayParameters<br/>spec.kube.envoyContainer.bootstrap.overlay"]

    subgraph DEPLOY["Deploy loop: Gateway reconciler (leader)"]
        direction TB
        R1["Helm render<br/>ConfigMap envoy.yaml, Deployment, Service"]
        R2["ApplyBootstrapOverlays<br/>merge, guardrails, node.metadata.xds_validation,<br/>envoy --mode validate, checksum"]
        R3["object overlays, or the<br/>override's post-processor"]
        R4["mount check, then<br/>WriteValidationInputs (xds_validation.json)"]
        R5["ReserveServicePorts"]
        R6["server-side apply,<br/>then BootstrapApplied condition + events"]
        R1 --> R2 --> R3 --> R4 --> R5 --> R6
    end

    subgraph CLUSTER["Kubernetes"]
        CM[("ConfigMap<br/>envoy.yaml<br/>xds_validation.json")]
        DEP[("Deployment<br/>checksum-config annotation")]
        POD[("Proxy pods")]
    end

    subgraph PODRT["Inside each proxy pod"]
        EI["envoyinit: locality,<br/>SYSTEM_CA_CERT"] --> ENV["Envoy"]
    end

    subgraph FEED["Feedback loop: KRT, translator, xDS (every replica)"]
        direction TB
        GV["GatewayValidation<br/>(per Gateway)"]
        IRG["ir.Gateway.ValidationInputs"]
        T["Translator<br/>route validation with the runtime layers,<br/>listener port rejection"]
        COV["bootstrapCoverage<br/>on each translation"]
        GATE["publishGate<br/>holds a new proxy's first snapshot<br/>until one is validated<br/>with its bootstrap"]
        GV --> IRG --> T --> COV --> GATE
        UCC["UniquelyConnectedClient.ValidationInputs<br/>(from node.metadata.xds_validation)"]
        UCC --> GATE
    end

    GWP --> R1
    R6 --> CM
    R6 --> DEP
    DEP --> POD
    CM -->|"envoy.yaml mounted at /etc/envoy"| EI
    POD --> EI
    ENV <-->|"ADS"| GATE

    CM -.->|"xds_validation.json"| GV
    ENV -.->|"node metadata in its xDS requests"| UCC
```

Two facts hold the loops together:

- **Each proxy reports the bootstrap it started with.** The deployer sets a summary
  of the merged bootstrap's validation inputs in its `node.metadata.xds_validation`:
  the SHA-256 of the runtime layers and the ports the bootstrap listens on.
  Envoy sends its node metadata on its xDS requests. A proxy without the key is
  treated as running Envoy's defaults on the constant ports.
- **Translation validates only against the current bootstrap:** the one described
  by the `ConfigMap`'s `xds_validation.json`, which new pods start with. The node
  metadata decides when a new proxy's first snapshot may be published.

## Where the bootstrap lives

Every place a copy of the bootstrap, or a summary of it, is stored:

| # | Where | What it holds | Written by | Read by |
|---|---|---|---|---|
| 1 | `GatewayParameters.spec.kube.envoyContainer.bootstrap.overlay.value` | The user's partial `Bootstrap` as proto JSON; the API server checks only that it is a non-empty object | the user | `resolvedKgatewayParameters.bootstrapOverlays` |
| 2 | Rendered `ConfigMap` key `envoy.yaml` (in memory) | Helm's generated bootstrap | [`configmap.yaml`](../../pkg/kgateway/helm/envoy/templates/configmap.yaml) | `ApplyBootstrapOverlays`, as the merge base |
| 3 | `ConfigMap` key `envoy.yaml` (in the cluster) | The current bootstrap: merged when there is an overlay, otherwise generated | `ApplyBootstrapOverlays` overwrites it | envoyinit |
| 4 | `node.metadata.xds_validation` in the merged bootstrap | `runtime_layers_sha256`, the result of `RuntimeLayersDigest` for the runtime layers, and `reserved_ports`, the ports the bootstrap listens on. Only for a Gateway with an overlay. Replaces any value the overlay set | `bootstrapoverlay.SetNodeValidation`, from `ApplyBootstrapOverlays` | KRT `UniquelyConnectedClient.ValidationInputs`, from the proxy's xDS requests |
| 5 | `ConfigMap` key `xds_validation.json` | `bootstrapoverlay.ValidationInputs` of the current bootstrap: the runtime layers (static layers only) and the ports it listens on. Only for a Gateway with an overlay whose proxy reads the generated `ConfigMap` | `WriteValidationInputs` | KRT `GatewayValidation` |
| 6 | Pod-template annotation `kgateway.dev/checksum-config` | SHA-256 of the bootstrap that was current when the pod template was written. A change rolls the pods. It does not say which bootstrap a pod's Envoy runs | Helm; `ApplyBootstrapOverlays` sets it for a Gateway with an overlay. A user's pod annotation with this name is replaced. | Deployment rollout |
| 7 | `OUTPUT_CONF` in the pod (default `/tmp/envoy.yaml`) | The bootstrap after envoyinit's changes, for debugging. Envoy gets the same content inline, as the `--config-yaml` argument | envoyinit | people debugging |
| 8 | stdin of `envoy --mode validate` | The prepared copy of the merged bootstrap. Each `path_config_source` path is `/dev/null`, because Envoy requires the path to exist but does not load the file in validate mode. The controller writes no files | `prepareProxyBootstrap` | `envoy --mode validate`, as the binary or in docker |
| 9 | `ConfigMap` annotation `kgateway.dev/bootstrap-validated-by` | The controller version (`version.Version`) that validated `envoy.yaml`. Set only for a Gateway with an overlay, when a validator is configured and the version is known | `ApplyBootstrapOverlays` | `ApplyBootstrapOverlays`, to skip validation |

The deployer goldens leave out the pod template's checksum annotation
(`sanitizeOutput` in
[`test/deployer/deployer_helm.go`](../../test/deployer/deployer_helm.go)).
[`checksum_test.go`](../../pkg/kgateway/deployer/checksum_test.go) checks that the
checksum changes when the bootstrap does.

## API and settings

| File | What it defines |
|---|---|
| [`gateway_parameters_types.go`](../../api/v1alpha1/kgateway/gateway_parameters_types.go) | `EnvoyBootstrap.Overlay`; `BootstrapOverlay`, with fields `MergeStrategy` and `Value`; and the `BootstrapMergeStrategy` enum, whose only value is `StructuredMerge`. `Value` is an `apiextensionsv1.JSON` that preserves unknown fields. The doc comments on these fields become the CRD's field descriptions, so they are the documentation users read. |
| [`conditions.go`](../../api/conditions/conditions.go) | The `kgateway.dev/BootstrapApplied` condition and its reasons. |
| [`doc.go`](../../api/v1alpha1/kgateway/doc.go) | `+kubebuilder:rbac` marker to write `events.k8s.io` events, generated into the chart's `role.yaml`. |
| [`helm_values_generator.go`](../../pkg/deployer/helm_values_generator.go) | The optional `ReportingObjectPostProcessor` interface and `PostProcessReport{Conditions, OwnedConditionTypes, Events}`, the way the deployer hands status back to the reconciler. |
| [`pkg/deployer/gateway_parameters.go`](../../pkg/deployer/gateway_parameters.go) | `deployer.Inputs.BootstrapValidator`. |
| [`ports.go`](../../pkg/kgateway/wellknown/ports.go) | `EnvoyReadinessPort` (8082), `EnvoyMetricsPort` (9091) and `EnvoyAdminPort` (19000). |

[`start.go`](../../pkg/kgateway/controller/start.go) builds the bootstrap validator with
`validator.BootstrapValidatorFor` and passes it through the controller config into
`deployer.Inputs`.

## Deploy loop

### Call sequence

```mermaid
sequenceDiagram
    autonumber
    participant Rec as gatewayReconciler.Reconcile
    participant Dep as Deployer
    participant GP as GatewayParameters (kgateway deployer)
    participant BP as bootstrapoverlay
    participant Val as BootstrapValidator
    participant API as API server
    participant SW as Gateway status writer

    Rec->>Dep: GetObjsToDeployWithReport(gw)
    Dep->>GP: GetValues(gw)
    Dep->>Dep: Helm render: ConfigMap (envoy.yaml), Deployment, Service, ...
    Dep->>GP: PostProcessObjectsWithReport(gw, rendered)
    GP->>GP: bootstrapOverlays: GatewayClass GWP, then Gateway GWP,<br/>then BootstrapOverlayProvider.BootstrapOverlays if the override has one
    GP->>BP: ApplyBootstrapOverlays(rendered, overlays, cfg)
    BP->>BP: ParseBootstrap(envoy.yaml), Apply(base, overlays)
    BP->>BP: RuntimeLayers, 64 KiB check,<br/>EncodeValidationInputs, SetNodeValidation
    BP->>BP: Marshal
    BP->>Val: ValidateBootstrap(merged)
    Val-->>BP: ok, ErrInvalidBootstrap, unavailable, or transient
    BP->>BP: write envoy.yaml, set checksum-config
    BP-->>GP: BootstrapOverlayOutcome
    GP->>GP: object overlays (or the override's PostProcessObjects)
    GP->>GP: BootstrapMountProblem
    GP->>GP: WriteValidationInputs: xds_validation.json, 1 MiB check
    GP->>GP: ReserveServicePorts
    GP-->>Dep: objs, PostProcessReport (condition, events)
    Dep-->>Rec: objs, report
    Rec->>API: DeployObjsWithSource (server-side apply)
    Rec->>SW: applyGatewayConditions(report): set in GatewayParametersStatus<br/>events recorded only when the condition changes
    Rec->>API: PruneRemovedResources
    SW->>API: update Gateway status with the conditions
```

Entry points:

- `gatewayReconciler.Reconcile` in
  [`gw_controller.go`](../../pkg/kgateway/controller/gw_controller.go).
- `Deployer.GetObjsToDeployWithReport` in
  [`pkg/deployer/deployer.go`](../../pkg/deployer/deployer.go). It calls
  `ReportingObjectPostProcessor` when the post-processor implements it, and
  `ObjectPostProcessor` otherwise.
- `GatewayParameters.PostProcessObjectsWithReport` in
  [`pkg/kgateway/deployer/gateway_parameters.go`](../../pkg/kgateway/deployer/gateway_parameters.go).
  Start here when reading the deployer: this function sets the order of every step
  below.

### Order of steps in `PostProcessObjectsWithReport`

1. **Collect the overlays.** `resolvedKgatewayParameters.bootstrapOverlays` (in
   [`bootstrap_overlays.go`](../../pkg/kgateway/deployer/bootstrap_overlays.go))
   returns the GatewayClass's overlay, then the Gateway's. A `GatewayParameters`
   referenced by both counts once.
2. **Let an override choose.** If the `HelmValuesGenerator` override implements
   `BootstrapOverlayProvider`, its `BootstrapOverlays` receives those overlays and
   returns the final list (see [Override `HelmValuesGenerator`](#override-helmvaluesgenerator)).
3. **Merge** with `ApplyBootstrapOverlays`, before the object overlays, so a
   `deploymentOverlay` can still change any object. With no bootstrap overlays this step is
   skipped and `ForgetBootstrapOverlayMetrics` clears the Gateway's metric series.
4. **Post-process the objects:** the `GatewayParameters` object overlays, or the
   override's `PostProcessObjects`.
5. **Check the mount** with `BootstrapMountProblem`, after the object overlays, so
   it sees the final volumes and env. The check reports a problem when:
   - something other than the generated `ConfigMap` is mounted at `/etc/envoy`;
   - the volume's `items` leave out the `envoy.yaml` key or put it at another file
     (`items` that keep `envoy.yaml` at `envoy.yaml` are valid);
   - the proxy container's env sets `INPUT_CONF` to a file other than
     `/etc/envoy/envoy.yaml`, or sets it with `valueFrom` (an empty value is treated
     as the default, `/etc/envoy/envoy.yaml`); or
   - a second volume is mounted at `/etc/envoy/envoy.yaml`.

   The check does not read `envFrom`, which only a `deploymentOverlay` can set. When
   `INPUT_CONF` comes from there, the overlay is reported as applied although the proxy
   reads another file. Set `INPUT_CONF` in the container's env instead, which takes
   precedence over `envFrom`.

   When there is no problem, `WriteValidationInputs` writes `xds_validation.json`
   and checks the `ConfigMap` against the API server's 1 MiB limit.
6. **Reserve Service ports** with `ReserveServicePorts`. This runs after the object
   overlays, so a `serviceOverlay` cannot add a reserved port back, and only for a
   Gateway that has an overlay and whose proxy mounts the generated `ConfigMap`.
7. **Build the report:** `bootstrapAppliedCondition` and
   `bootstrapOverlayEvents`. For a Gateway without an overlay, the report only lists
   the condition type in `OwnedConditionTypes`, so the status writer removes the
   condition.

An override that implements `ObjectPostProcessor` but not `BootstrapOverlayProvider`
takes a shorter path: its `PostProcessObjects`, and a report that only owns the
condition type (see
[Override `HelmValuesGenerator`](#override-helmvaluesgenerator)).

When the merge fails, the deployer still runs step 4 on the objects rendered without
the bootstrap overlay. That tells it:

- which proxy image the failure holds back (`withRenderedProxy`);
- whether the proxy reads the generated bootstrap
  (`BootstrapOverlayError.MountProblem`);
- whether the object overlays apply (`BootstrapOverlayError.ObjectsErr`).

For a Gateway that already exists in the cluster, the reconciler sets `Accepted`
from `ObjectsErr` alone. A failed bootstrap overlay does not by itself make the
Gateway not accepted, but an object overlay that does not apply still does.

### `ApplyBootstrapOverlays`

In [`bootstrap_overlays.go`](../../pkg/kgateway/deployer/bootstrap_overlays.go), in
order:

| Step | Code | Failure | Managed paths known |
|---|---|---|---|
| Find and parse the generated bootstrap | `findBootstrapConfigMap`, `bootstrapoverlay.ParseBootstrap` | controller defect | no |
| Merge | `bootstrapoverlay.Apply(base, overlays)` (see [Merge engine](#merge-engine-pkgkgatewaybootstrapoverlay)) | invalid overlay (`*InvalidOverlayError`); any other error is a controller defect | no |
| Encode the runtime layers | `RuntimeLayers`, `EncodeRuntimeLayers` | invalid overlay when over 64 KiB, since the translator adds them to each Envoy validation run | no |
| Encode the validation inputs | `ListenerPorts`, `EncodeValidationInputs` | controller defect | no |
| Set the summary in the node metadata | `bootstrapoverlay.SetNodeValidation` | none | no |
| Marshal the merged bootstrap | `bootstrapoverlay.Marshal` | controller defect | no |
| Check the size of the merged bootstrap | `maxMergedBootstrapSize` | rejected when over 124 KiB. envoyinit passes the bootstrap to Envoy as one command-line argument, and Linux limits one argument to 128 KiB with 4 KiB memory pages. The other 4 KiB is for what envoyinit adds | yes |
| Validate the merged bootstrap with Envoy, unless this controller version already did | `cfg.alreadyValidated`, `cfg.Validator.ValidateBootstrap` (see [Validating with Envoy](#validating-the-merged-bootstrap-with-envoy-pkgvalidator)) | Envoy rejected it, or could not run; `Retry` is set only for a transient failure | yes |
| Write it back | the YAML into `envoy.yaml`; the controller version into `kgateway.dev/bootstrap-validated-by`; its SHA-256 into `kgateway.dev/checksum-config` | none | no |

Validation is skipped when the live `ConfigMap`, from the informer cache, holds the
merged bootstrap in `envoy.yaml` and its `kgateway.dev/bootstrap-validated-by`
annotation names this controller version. So a restart or a leader change does not
run Envoy again for each Gateway. After an upgrade, which can bundle a different
Envoy, each Gateway is validated once. Rejections are not recorded.

The skip compares only the version string, which the build sets from `VERSION`. Two
builds with the same `VERSION` count as the same controller, even when they bundle
different Envoy images. The Makefile default `VERSION` is `v1.0.1-dev`, so local
builds share it unless `VERSION` is set. After such a rebuild, a Gateway is not
validated again until its bootstrap changes. To force validation, remove the
annotation from the Gateway's `ConfigMap`.

Each failure returns a `BootstrapOverlayError` with reason `ValidationFailed`. The
error message says which failure it is. When the managed
paths are known, `pathsKnown()` is true, and the
`kgateway_controller_bootstrap_overlay_managed_paths` metric is updated from
`ManagedPaths`. Otherwise the metric keeps its earlier series.

The result, `BootstrapOverlayOutcome`, contains the encoded validation inputs in a
private field, so only `WriteValidationInputs` can write them. Its public fields feed
the condition message (`ManagedPaths`, `RemovedServicePorts`), `ReserveServicePorts`
(`BootstrapPorts`) and the mount check (`ConfigMapName`).

### One bootstrap key

Every pod reads `envoy.yaml` from the generated `ConfigMap`. Kubelet updates a
mounted `ConfigMap` in place, and Envoy reads its bootstrap only when it starts. So
an Envoy that restarts during a rollout loads the current bootstrap, even in a pod
of the old ReplicaSet. It reports that bootstrap's summary in its node metadata, so
the first-snapshot hold checks the bootstrap it runs.

Example: Gateway `gw` with an overlay.

```yaml
# ConfigMap gw (owned by Gateway gw)
data:
  envoy.yaml: |
    node:
      metadata:
        role: kgateway-kube-gateway-api~default~gw
        xds_validation:
          reserved_ports: [8082, 9091, 19000]
          runtime_layers_sha256: 3f2a…    # SHA-256 of the runtime layers in xds_validation.json
    ...
  xds_validation.json: '{"runtimeLayers":{"layered_runtime":{...}},"reservedPorts":[8082,9091,19000]}'
  # xds_ca_sds.json, ca.crt, ... unchanged; they rotate in place
---
# Deployment gw, pod template
metadata:
  annotations:
    kgateway.dev/checksum-config: bbb…
spec:
  containers:
  - name: kgateway-proxy
    volumeMounts:
    - name: envoy-config        # must be the generated ConfigMap at /etc/envoy
      mountPath: /etc/envoy
```

When the `ConfigMap` would exceed the API server's 1 MiB limit,
`WriteValidationInputs` returns a `BootstrapOverlayError` with reason
`ValidationFailed`. A Gateway without an overlay gets no validation inputs, so its
`ConfigMap` is the one Helm renders.

### Service ports

For every Gateway, `GetPortsValues` leaves Gateway listeners on the constant
reserved ports (8082, 9091, 19000) off the `Service`. Ports set in the
`GatewayParameters` `service.ports` are not filtered. For a Gateway with an overlay, `ReserveServicePorts` also
removes each Gateway listener port the merged bootstrap listens on
(`BootstrapOverlayOutcome.BootstrapPorts`), records them in `RemovedServicePorts` for
the condition message, and returns `ValidationFailed` if that would leave the `Service`
with no ports. `targetPort` resolves the target port of each `Service` port as
Kubernetes does: an unset target port defaults to the `Service` port, and a named target
port is resolved from the rendered `Deployment`'s container ports. `ReserveServicePorts`
is skipped when the proxy does not mount the generated `ConfigMap`, since the proxy then
listens on the default ports only.

### Reporting

- `bootstrapAppliedCondition` builds the condition from the outcome and the
  mount problem, with reason `Applied`, `ManagedPathsOverridden` or
  `BootstrapNotMounted`. The message lists the managed paths and the ports left off
  the `Service`; for `BootstrapNotMounted` it gives only the mount problem.

  An overlay that fails the merge or validation returns a `BootstrapOverlayError`
  before the mount check runs. The Gateway's objects are not deployed, and
  `BootstrapApplied` is False with the error's reason, even when the
  bootstrap is not mounted. `PostProcessObjectsWithReport` then runs
  `BootstrapMountProblem` on the objects rendered without the overlay and sets
  `BootstrapOverlayError.MountProblem`. The reconciler appends `MountNote()` after
  the truncated overlay error, so the message says that the overlay has no effect on
  the proxy and that removing it deploys the held-back objects.
- `bootstrapOverlayEvents` returns one `Warning` event per managed path, or one for
  `BootstrapNotMounted`. `BootstrapOverlayError.Events` returns one for the failure.
- `recordBootstrapOverlayManagedPaths` in
  [`metrics.go`](../../pkg/kgateway/deployer/metrics.go) sets the gauge
  `kgateway_controller_bootstrap_overlay_managed_paths{namespace,name,path}`.
- The reconciler does not write the condition to the Gateway. Its
  `applyGatewayConditions` sets the report's conditions in
  `reports.GatewayParametersStatus`, next to the result that becomes
  `Accepted=False/InvalidParameters`. The Gateway status writer is the only writer of
  Gateway conditions. `BuildGWStatus` in
  [`pkg/reports/status.go`](../../pkg/reports/status.go) applies them with
  `deployerConditions` in
  [`pkg/reports/gateway_parameters.go`](../../pkg/reports/gateway_parameters.go).
- The report's `OwnedConditionTypes` lists `kgateway.dev/BootstrapApplied`, so
  the status writer removes the condition when the report does not set it, for
  example when the overlay is removed.
- The status writer applies the conditions only when they were set for the Gateway's
  current generation or a later one. Until then, the Gateway keeps the
  `BootstrapApplied` condition it has. This covers a new leader before the deployer's
  first pass, and a spec edit the deployer has not reconciled yet.
- The reconciler sets the report's conditions after the objects are deployed and
  before it prunes, so the conditions are set even when the prune fails.
- When the Gateway has no valid ports, or the deploy fails, the reconciler passes no
  conditions to `GatewayParametersStatus.Set`. `Set` then keeps the conditions it has
  stored for the Gateway, so the Gateway keeps its `BootstrapApplied` condition.
- `applyGatewayConditions` records the events only when a condition's status, reason
  or message differs from the one it last set, so reconciles that change nothing do
  not repeat events. After a controller restart, it has set nothing, so it compares
  with the Gateway's status.
- When there is no report, as for a self-managed Gateway, the status writer removes
  any `BootstrapApplied` condition left on the Gateway, and the reconciler clears its
  metric.
- When the deployer has no objects for the Gateway, as for a self-managed Gateway,
  `removeValidationInputs` removes `xds_validation.json` from the generated
  `ConfigMap`. The Gateway's configuration is then validated with Envoy's defaults and
  the constant ports. The old proxy `Deployment` and the rest of the `ConfigMap` stay.
  If Envoy restarts in one of the old pods, it still reports the overlay's inputs. When
  those differ from the defaults, the pod is held, so delete the old `Deployment` once
  the self-managed proxy serves traffic.
- When a Gateway moves to a GatewayClass of another controller, the reconciler
  removes what it stored for the Gateway in `GatewayParametersStatus` and clears its
  metric. The status writer writes nothing for a Gateway that kgateway does not
  translate, so a `BootstrapApplied` condition already on the Gateway stays there.
- How the stored conditions reach the Gateway is described in
  [Status Syncing](status-syncing.md#the-gateway-deployers-contribution).
- `truncateText` keeps text within the API server's limits: an overlay error is cut
  to 4096 bytes before it goes into a condition message, `applyGatewayConditions`
  cuts each message to 32768 bytes before it compares it with the one it last set,
  and `recordEvents` cuts each note to 1024 bytes. The full text is logged.

### Failure handling in the reconciler

On every failure path, **none of the Gateway's objects are applied**, so a running
proxy keeps its last good bootstrap. The generated `ConfigMap` is one of those
objects, so when xDS TLS is enabled, a rotated `ca.crt` does not reach a failing
Gateway's proxy until the failure clears.

```mermaid
flowchart TB
    E["GetObjsToDeployWithReport error"] --> NP{"ErrNoValidPorts?"}
    NP -->|yes| X0["mark parameters valid, keep BootstrapApplied,<br/>return err; the translator reports the listener problem"]
    NP -->|no| A{"ctx done?"}
    A -->|yes| X1["return err"]
    A -->|no| C{"*BootstrapOverlayError?"}
    C -->|yes| D["BootstrapApplied=False,<br/>reason from the error"]
    D --> F{"proxy's Deployment<br/>exists in the cluster?"}
    F -->|no: no proxy yet| G["also Accepted=False<br/>InvalidParameters"]
    F -->|"yes, or name unknown<br/>(controller defect)"| H["Accepted from the object overlays' result:<br/>InvalidParameters only if they do not apply"]
    H --> HB["if the rendered image differs from the live one,<br/>name both + ProxyImageHeldBack event"]
    G --> I{"Retry?"}
    HB --> I
    I -->|yes| X3["return err: requeue with backoff"]
    I -->|no| X4["return nil: wait for a<br/>GatewayParameters, GatewayClass<br/>or controller change"]
    C -->|no| L["existing path: Accepted=False<br/>InvalidParameters, remove<br/>BootstrapApplied, return err"]
```

The held-back image comes from `HeldBackProxyImage` in
[`proxy_image.go`](../../pkg/kgateway/deployer/proxy_image.go), which compares the
proxy container image in the live `Deployment` with the one the deployer rendered.

## Merge engine: `pkg/kgateway/bootstrapoverlay`

The package uses no Kubernetes types; it works only on Envoy protos. Read it after
`ApplyBootstrapOverlays`.

| File | Role |
|---|---|
| [`parse.go`](../../pkg/kgateway/bootstrapoverlay/parse.go) | Blank-imports `pkg/utils/filter_types`, so `protojson` can resolve every `@type` `envoyproxy/go-control-plane` defines, plus the cncf/xds `TypedStruct` wrappers. `ParseBootstrap` (YAML to JSON to `protojson`). `parseOverlay` parses strictly, so an unknown field is an error. `Marshal` writes snake_case YAML with sorted keys, so the checksum is stable across builds. `ListenerPorts` returns the admin port and the ports of each static listener's address and additional addresses, skipping UDP, pipe and internal addresses. It includes a listener with `bind_to_port` false, because Envoy rejects a second listener on the address of a listener that does not bind. |
| [`apply.go`](../../pkg/kgateway/bootstrapoverlay/apply.go) | `Apply`, the reserved-name checks, and the runtime layer name check. |
| [`merge.go`](../../pkg/kgateway/bootstrapoverlay/merge.go) | `mergeOverlay` and the list rules, and the rule for `Any`, `Duration`, `Timestamp` and wrapper values. |
| [`managed.go`](../../pkg/kgateway/bootstrapoverlay/managed.go) | `managedPaths` and `checkNewStaticNames` (the `user_` prefix). |
| [`validation.go`](../../pkg/kgateway/bootstrapoverlay/validation.go) | `RuntimeLayers` (static runtime layers only), their canonical encoding and digest, `ValidationInputs`, the node metadata summary (`SetNodeValidation`, `GetNodeValidation`), and the key and annotation names. |

### `Apply`

```text
for each overlay, all checked before any is merged, so the errors list every
problem:
  parseOverlay          strict protojson; unknown field → error,
                        and skip the checks below
  checkReserved         SYSTEM_CA_CERT secret; non-static runtime layer;
                        a name repeated within one overlay
  checkNewStaticNames   new static cluster or listener without the user_ prefix
  claimLayers           runtime layer name used by the base or an earlier overlay
                        (all three run; any problem → skip the two steps below)
  managedPaths          record each managed path it sets
any check failed → errors.Join of the InvalidOverlayErrors
merged = clone(base); mergeOverlay(merged, overlay) for each, in order
```

Each problem the per-overlay checks find becomes its own
`InvalidOverlayError` that names the source resource. A check reads only its own
overlay, the base, and the runtime layer names of earlier overlays, never a merged
result, so one invalid overlay does not hide another's problems. `Apply` joins the errors with
`errors.Join`, so the condition message has one line per problem.

### Merge rules

| Shape | Rule | How |
|---|---|---|
| scalar | overlay replaces | `proto.Merge` |
| message | merged field by field | `proto.Merge` |
| `google.protobuf.Any`, `Duration`, `Timestamp`, and wrappers such as `UInt32Value` | overlay replaces whole | `clearReplacedValues` clears the base's value first. Otherwise `proto.Merge` merges the fields separately and skips zero fields: an overlay `Any` with an empty payload would keep the base's payload under the overlay's type URL, a `Duration` of `5s` over `1.5s` would give `5.5s`, and a wrapper holding `0` or `false` would keep the base value |
| map entry | overlay replaces whole | `proto.Merge` |
| ordinary list | overlay entries **before** base entries | `proto.Merge` appends, then `prependOverlayEntries` / `moveLastToFront` |
| `static_resources.{clusters,listeners,secrets}`, `overload_manager.resource_monitors` | merged **by name**: the same name replaces whole, a new name appends | `mergeByName` |
| `layered_runtime.layers` | inserted just **before the first admin layer**, or at the end when there is none | `slices.Insert` at the admin layer's index |

### Managed paths

`managedPaths` reports:

- `node`, `dynamic_resources`, `admin.address` and
  `cluster_manager.local_cluster_name`, when the overlay sets them.
- Every overlay entry in the four named lists whose name matches an entry of the
  **generated** bootstrap, reported as `static_resources.clusters[name=xds_cluster]`
  and so on. The names come from the base bootstrap passed to `Apply`, so an entry
  that a later release adds to the generated bootstrap becomes managed without a
  code change.

The overlays apply as written, and the deployer reports each managed path.

`checkNewStaticNames` rejects a static cluster or listener whose name neither
matches a generated entry nor starts with `UserNamePrefix` (`user_`). Envoy ignores
a cluster or listener from xDS that has the same name as a static one, so a static
entry named like a translated cluster or listener would replace that backend or
Gateway listener. `NewBackendObjectIR`'s doc comment in
[`pkg/pluginsdk/ir/backend.go`](../../pkg/pluginsdk/ir/backend.go) tells plugins not to
use the cluster name prefix `user`, or one that starts with `user_`. No check enforces
this.

## Validating the merged bootstrap with Envoy: `pkg/validator`

```mermaid
flowchart LR
    F["BootstrapValidatorFor(configured)<br/>factory.go"] -->|"CACHE mode, or the fallback<br/>when configured cannot"| CV["cachingValidator.ValidateBootstrap<br/>withIdentityPlaceholders,<br/>LRU keyed by that copy's content,<br/>singleflight; caches accepts and rejections only"]
    F -->|"BINARY mode"| BV
    CV --> BV["binary or docker validator<br/>.ValidateBootstrap"]
    BV --> VP["validateProxyBootstrap<br/>bootstrap.go"]
    VP --> PP["prepareProxyBootstrap:<br/>node.id placeholder,<br/>SYSTEM_CA_CERT placeholder,<br/>path_config_source → /dev/null"]
    PP --> RUN["envoy --mode validate<br/>--config-path /dev/fd/0 -l critical<br/>[--log-format %v]"]
    RUN --> CL["classifyRunError"]
```

`BootstrapValidator` is separate from the xDS `Validator`.
`BootstrapValidatorFor` reuses the configured validator when it can validate
bootstraps, and otherwise uses the Envoy binary behind a cache. The copy
`prepareProxyBootstrap` hands to Envoy matches what the pod runs: Envoy in the pod
gets `node.id` from `--service-node` and the CA secret from envoyinit, so the
validator adds stand-ins for both.

The caching validator validates, and keys its cache on, a copy with these
per-Gateway values replaced by placeholders (`withIdentityPlaceholders`):

- the local cluster name, in `cluster_manager.local_cluster_name` and `node.cluster`
- the `role` string in `node.metadata`

Every equal string is replaced, including the static cluster named after the local
cluster, a route to it inside an `Any`, and map keys. Equal strings stay equal and
different strings stay different. Envoy does not parse the generated names, so the
validation result does not change. Gateways with the same GatewayParameters and overlays
then share one validation result.

Only generated values are replaced. A value from an overlay can equal the value of
another field that Envoy parses, such as an IP address or a regex, and replacing it there
could change whether Envoy accepts the bootstrap:

- The cluster name is replaced only when `node.cluster` and `local_cluster_name` are the
  same and are a valid DNS name. Envoy requires `local_cluster_name` to name a static
  cluster, and the name of every other static cluster contains `_`, which a DNS name
  cannot.
- `role` is replaced only when it is the role kgateway generates for the Gateway that
  `local_cluster_name` is named after.

A Gateway whose overlay sets one of these values is validated separately.

A cached rejection is reported with each Gateway's own values. A bootstrap that already
holds a placeholder is validated as is, without the cache.

The validator keeps the bootstrap's own `application_log_config.log_format`,
because a log format Envoy rejects would stop the proxy too. When the bootstrap sets
no log format, `--log-format %v` makes Envoy print only the rejection reason. When
it sets one, the reason can be unreadable in that format, so if Envoy rejects the
bootstrap, the validator runs it again without the log format and, if that run also
fails, reports its reason.

`prepareProxyBootstrap` leaves TLS file paths as they are. When Envoy loads the
bootstrap, it opens each TLS file that a static cluster or listener uses, directly
or through a static secret. A file mounted only in the proxy pod does not exist in
the controller container, so an overlay that uses one fails with `ValidationFailed`.
Envoy does not open the files of a static secret that nothing uses, so such a
secret passes. An overlay can supply public TLS material (a CA, a
CRL) inline, or trust `SYSTEM_CA_CERT`. A private key supplied inline would be
stored in the `GatewayParameters` and the generated `ConfigMap`, so overlays cannot
set up mutual TLS until TLS file paths are supported.

Supporting TLS file paths is a follow-up. Validation would substitute placeholder
files, as xDS validation does for translated resources with the helper in
[`tls_files.go`](../../pkg/xds/bootstrap/tls_files.go), but that helper covers only
the certificate, key and CA; a CRL, a PKCS#12 bundle and an OCSP staple each need
their own placeholder.

`prepareProxyBootstrap` does not replace a `path_config_source` path inside a
`TypedStruct`, because `walkMessages` sees the wrapped message as a generic `Struct`.
An overlay with such a path fails with `ValidationFailed` when the controller container
does not have the file. Write the message with its own `@type` instead.

`classifyRunError` and the docker runner's exit-code handling sort the result:

| Envoy outcome | Error | Reason | Retried? |
|---|---|---|---|
| Envoy exits non-zero, or crashes on a signal other than SIGKILL | `ErrInvalidBootstrap` | `ValidationFailed` | no |
| Binary or docker missing, image has no Envoy or cannot run it (docker 126/127) | `ErrBootstrapValidatorUnavailable` | `ValidationFailed`; the message says the controller cannot run Envoy | no; a controller `Deployment` or settings change restarts the controller |
| Timeout, SIGKILL (likely OOM), docker 125 | other error | `ValidationFailed`; the message says the controller could not validate and retries | yes |
| The caller's context ended | context error | none; the controller is stopping | n/a |

## Inside the proxy pod: `pkg/envoyinit`

`RunEnvoy` in [`run.go`](../../pkg/envoyinit/run.go):

1. Reads the file `INPUT_CONF` names, `/etc/envoy/envoy.yaml` by default.
2. **`locality.AddToBootstrap`**: sets `node.locality` in the bootstrap from the
   `KGATEWAY_NODE_*` env vars or the pod's topology labels. It changes no other
   value, so `node.metadata.xds_validation` reaches Envoy unchanged.
3. **`addSystemCASecret`**: when `getOSRootFilePath` finds the OS CA bundle,
   appends the `SYSTEM_CA_CERT` static secret. It edits the bootstrap as YAML, not
   as a `Bootstrap` proto, so envoyinit does not need to link every `@type` an
   overlay might use; only Envoy decides whether the bootstrap is valid.
4. Writes a copy to `OUTPUT_CONF` (default `/tmp/envoy.yaml`) for debugging,
   ignoring a write error, then exec Envoy with the bootstrap inline in
   `--config-yaml`.

## Feedback loop: what translation knows about the bootstrap

### KRT collections

```mermaid
flowchart LR
    CMs[("ConfigMaps")] -->|"by generated name,<br/>owned by the Gateway"| GV["GatewayValidation"]
    GS["gatewaySpecs"] --> GV
    GV -->|"Validation"| GW["GatewayIndex.Gateways<br/>ir.Gateway.ValidationInputs"]
    REQ[("xDS request<br/>node.metadata.xds_validation")] --> UCC["UniquelyConnectedClient.ValidationInputs"]
    Pods[("Pods")] --> LP["LocalityPod"] -->|"the client has a pod"| UCC
```

**`GatewayValidation`** lives in
[`validation_bootstraps.go`](../../pkg/krtcollections/validation_bootstraps.go) and
is built in `NewGatewayIndex` in
[`policy.go`](../../pkg/krtcollections/policy.go). It decodes the validation inputs
in `xds_validation.json` from the Gateway's generated `ConfigMap` into
`ir.GatewayValidationInputs{RuntimeLayers, ReservedPorts}`
([`validation_bootstrap.go`](../../pkg/pluginsdk/ir/validation_bootstrap.go)).
It selects the `ConfigMap` by its generated name (`SafeGatewayLabelValue`) and requires
the Gateway to own it. A copy of the `ConfigMap` with another name is ignored.
`Inputs` is `nil`, meaning Envoy's defaults and the constant ports, when that
`ConfigMap` does not exist or does not have the key, when the key does not decode, or
when it sets neither runtime layers nor ports. If only the runtime layers fail to
parse, the ports are still used. `Equals` compares the encoded runtime layers
and ports, so a change to another key in the `ConfigMap` does not re-run Gateway
translation.

`NewGatewayIndex` sets `ir.Gateway.ValidationInputs` in the wrapper around the
Gateway transformation, not inside it, so the field is set even when a custom
`WithGatewayForEnvoyTransformationFunc` replaces the transformation.

The proxy's own bootstrap reaches xDS separately. `deriveClientIdentity` in
[`uniqueclients.go`](../../pkg/krtcollections/uniqueclients.go) calls
`podValidationInputsFromNode` (in `validation_bootstraps.go`) on the node of each
request, and sets `ir.PodValidationInputs{RuntimeLayersDigest, Ports}` on
the client. It does this only when it finds the client's pod. A node without the
key, or with a value that does not decode, gets Envoy's defaults and the constant
ports. Envoy sends the node on every request, so the metadata holds the digest of
the runtime layers and not the layers themselves, which can be up to 64 KiB.

When the inputs are not the defaults, `KeyedByValidationInputs` (in
[`model.go`](../../pkg/pluginsdk/ir/model.go)) adds their hash as the last segment
of the client's key. Proxies that started with different bootstraps then never
share a client. A proxy with the defaults keeps the key it has without an overlay.

### Consumers of `ir.Gateway.ValidationInputs`

1. **Route validation.** `validatorForGateway` in
   [`gateway_validator.go`](../../pkg/kgateway/translator/irtranslator/gateway_validator.go)
   wraps the strict-mode validator when the Gateway has non-empty runtime
   layers. `gatewayValidator.Validate` appends them to each
   validation bootstrap, the one the validator builds for each Envoy run. Every
   validation call for the Gateway's routes uses the wrapped validator. Policy and
   backend validation do not, and keep Envoy's defaults.
2. **Listener ports.** `validate.ListenerPortForBootstrap` in
   [`validate/gateway.go`](../../pkg/kgateway/validate/gateway.go), called from
   [`listener/validation.go`](../../pkg/kgateway/translator/listener/validation.go),
   rejects a listener on a constant port or on a port the current bootstrap listens
   on. When the overlay added the port, the message says so.
3. **Bootstrap coverage.** `newBootstrapCoverage` in
   [`bootstrap_coverage.go`](../../pkg/kgateway/proxy_syncer/bootstrap_coverage.go)
   records, on the proxy syncer's per-Gateway resources (`validatedInputs`), the
   digest of the runtime layers and the reserved ports each translation was
   validated with. Under
   standard validation no route is run through Envoy, so instead of the Gateway's
   runtime layers it records that a pod with any runtime layers is covered,
   and only the ports are compared. The record is
   part of `Equals`, so a translation that differs only in this record is still
   passed on to the per-client snapshots.

### Holding a new proxy's first snapshot

```mermaid
sequenceDiagram
    autonumber
    participant Pod as New proxy pod (bootstrap bbb)
    participant XDS as xDS server
    participant KRT as KRT (pods)
    participant TR as Translation
    participant PC as snapshotPerClient
    participant G as publishGate

    Pod->>XDS: connect (node.metadata.role, node.metadata.xds_validation)
    XDS->>KRT: deriveClientIdentity: find the pod
    KRT-->>XDS: LocalityPod
    Note over XDS: client.ValidationInputs = {digest of bbb, ports},<br/>read from the node metadata
    PC->>PC: bootstrapUnvalidated = !coverage.covers(client.ValidationInputs)
    PC->>G: XdsSnapWrapper(bootstrapUnvalidated=true)
    G->>G: holdUnvalidatedBootstrapLocked:<br/>not published, not warm, pod not Ready → hold, log once
    KRT->>TR: GatewayValidation now holds bbb
    TR->>PC: new translation, coverage = bbb
    PC->>G: XdsSnapWrapper(bootstrapUnvalidated=false)
    G->>Pod: setSnapshot (logs the release)
```

`perclient.go` sets `bootstrapUnvalidated` on a client's snapshot when
`bootstrapCoverage.covers` reports that the translation was not validated with the
client's bootstrap. `holdUnvalidatedBootstrapLocked` in
[`publish_gate.go`](../../pkg/kgateway/proxy_syncer/publish_gate.go) does not send
a flagged snapshot to a new proxy; a proxy that already has configuration is never
held. `XdsSnapWrapper.Equals` compares the flag, so a new translation that differs
only in what it was validated with still produces a new snapshot, and that snapshot
ends the hold.

The gate tracks clients by key. Pods with identical labels (same ReplicaSet, same
node) share a key only when they also report the same validation inputs, so every
stream of a key reports the same inputs. The gate never holds a client key that:

- has been sent a snapshot since the key's first stream connected;
- reported an xDS version it accepted earlier (the code calls this client *warm*,
  and a client with no configuration *cold*);
- has an xDS stream that was accepted while its pod was Ready (`HasReadyPodStream`
  in `uniqueclients.go`). A reconnecting Envoy sends its listener request only after
  CDS, so until then its pod's readiness is the only thing that tells it apart from
  a new proxy. A pod can still show Ready just after its Envoy container restarts.
  That proxy is not held, so until the next translation it can get configuration
  validated with the earlier bootstrap.

Usually there is no hold: the deployer applies the `ConfigMap` before the
`Deployment` (`SortByKindPriority` in `pkg/deployer/deployer.go`), so a translation
validated with a new pod's bootstrap already exists when the pod connects. The hold
matters in four cases:

- Translation lags behind the `ConfigMap` write. This includes an Envoy in a pod of
  the old ReplicaSet that restarts during a rollout: it reads the current
  bootstrap, so it is released the same way as a new pod.
- Kubelet serves `ConfigMap` volumes from a watch-based cache, so a pod created
  right after the `ConfigMap` write can start with the previous bootstrap. When its
  ports, or under strict validation its runtime layers, differ from the current
  bootstrap's, no translation is validated with its bootstrap, so the pod stays
  unready until its Envoy restarts. The default startup probe restarts the
  container after 60 failed checks, about one minute, and the restarted Envoy reads
  the current bootstrap. A pod without a startup probe stays held until it is
  deleted.
- The deployer reports a mount problem, so the Gateway has no validation inputs,
  and the proxy starts with the merged bootstrap anyway: `INPUT_CONF` is set with
  `valueFrom` and names `/etc/envoy/envoy.yaml`, or the mounted `ConfigMap` is a
  copy of the generated one. When the inputs the proxy reports differ from Envoy's
  defaults and the constant ports, each new pod is held until the mount problem is
  fixed.
- The controller restarts while a runtime layer or port change rolls out. An old pod
  that is not Ready when it reconnects, such as one that is draining, can have its
  first snapshot held. The proxy then reports the listener version it accepted
  earlier, but the gate does not check the held snapshot again. The pod keeps its
  current configuration and gets no updates, such as new endpoints, until a change
  produces a new snapshot.

The hold is reported only in the controller log: one `Info` line when it starts and
one when it ends. No condition or metric reports it.

The hold has no time limit. The first-publish time limit, which bounds the wait for
referenced clusters, does not end it. If a deferred snapshot started that limit
before the hold, the limit keeps running during the hold, and a validated snapshot
still waiting for referenced clusters gets only the time that remains. Otherwise the
limit starts with the first validated snapshot.

With pod locality off (`DISABLE_POD_LOCALITY_XDS=true`), a client has no pod and is
never held.

## A change, end to end

The user edits an overlay on a running Gateway, changing its bootstrap from `aaa` to
`bbb`.

```mermaid
sequenceDiagram
    autonumber
    participant U as User
    participant R as Reconciler
    participant K as Kubernetes
    participant P as KRT + translator
    participant O as Old pods (aaa)
    participant N as New pods (bbb)

    U->>K: update GatewayParameters
    K->>R: GatewayParameters event → reconcile
    R->>R: merge, validate, envoy.yaml = bbb (node metadata = bbb),<br/>xds_validation.json = bbb, checksum-config = bbb
    R->>K: apply ConfigMap, Service, Deployment<br/>(SortByKindPriority order)
    K->>P: xds_validation.json changed
    P->>P: routes validated with bbb,<br/>listeners on bbb's ports rejected
    P->>O: same xDS: an old pod rejects a RouteConfiguration<br/>only bbb accepts and keeps its last one
    K->>N: new ReplicaSet creates pods, which read envoy.yaml = bbb
    N->>P: connect, node metadata reports bbb,<br/>covered by bbb → snapshot sent
    K->>K: old ReplicaSet scaled to 0, old pods exit
```

## Override `HelmValuesGenerator`

A downstream project can replace Helm value generation with
`GatewayParameters.WithHelmValuesGeneratorOverride`. What happens to bootstrap
overlays depends on the interfaces the override implements:

| Override implements | Behavior |
|---|---|
| neither `ObjectPostProcessor` nor `BootstrapOverlayProvider` | kgateway's `GatewayParameters` bootstrap overlays and object overlays apply as usual |
| `ObjectPostProcessor` only | The override's post-processor runs in place of both the bootstrap overlays and the object overlays, so no bootstrap overlay is applied and no condition is set |
| `BootstrapOverlayProvider`, with or without `ObjectPostProcessor` | The override chooses the bootstrap overlays, and sets `Source.Kind` so messages name its own resource kind. kgateway merges, validates, writes the validation inputs, reserves Service ports and reports. kgateway's object overlays apply unless the override also implements `ObjectPostProcessor`, whose post-processor then replaces them and runs after the merge |

An override must set the chart's `gateway.fullnameOverride` to the Gateway's name, as
kgateway does. The chart names the generated `ConfigMap` with it, and
`newGatewayValidation` finds the `ConfigMap` by the Gateway's name. With another name,
the translator uses Envoy's defaults and the default reserved ports instead of the
overlay's validation inputs. Under strict validation, a route that needs the overlay's
runtime layers is then dropped. The first-snapshot hold also keeps a new proxy unready
when its bootstrap's runtime layers or ports are not covered by those defaults.

## Tests

| Area | Tests |
|---|---|
| Merge engine | [`apply_test.go`](../../pkg/kgateway/bootstrapoverlay/apply_test.go), [`parse_test.go`](../../pkg/kgateway/bootstrapoverlay/parse_test.go), [`validation_test.go`](../../pkg/kgateway/bootstrapoverlay/validation_test.go) |
| Deployer | [`bootstrap_overlays_test.go`](../../pkg/kgateway/deployer/bootstrap_overlays_test.go) (node metadata, validation inputs, size limit, ports, mount check, condition, metric), [`bootstrap_parse_test.go`](../../pkg/kgateway/deployer/bootstrap_parse_test.go), and the deployer goldens in [`test/deployer/testdata`](../../test/deployer/testdata) |
| Reconciler | [`controller_test.go`](../../pkg/kgateway/controller/controller_test.go) |
| Envoy validation | `pkg/validator` tests |
| envoyinit | [`run_test.go`](../../pkg/envoyinit/run_test.go) (the `SYSTEM_CA_CERT` secret) |
| KRT | [`validation_bootstraps_test.go`](../../pkg/krtcollections/validation_bootstraps_test.go), [`uniqueclients_test.go`](../../pkg/krtcollections/uniqueclients_test.go), `TestHarnessGatewayValidationInputsEquals` in [`equality_harness_test.go`](../../pkg/pluginsdk/ir/equality_harness_test.go) |
| Translator | [`gateway_validator_test.go`](../../pkg/kgateway/translator/irtranslator/gateway_validator_test.go) (real Envoy, with bootstraps that raise and lower the RE2 program-size limit), [`validate/gateway_test.go`](../../pkg/kgateway/validate/gateway_test.go), `TestBootstrapReservedPort*` in [`listener/validation_test.go`](../../pkg/kgateway/translator/listener/validation_test.go), goldens under `pkg/kgateway/translator/gateway/testutils/{inputs,outputs}/bootstrap-validation/` |
| Publish gate | [`bootstrap_coverage_test.go`](../../pkg/kgateway/proxy_syncer/bootstrap_coverage_test.go) |
| E2E | [`test/e2e/features/bootstrapoverlays`](../../test/e2e/features/bootstrapoverlays/suite.go): `TestOverlayApplied`, `TestManagedPathOverridden`, `TestFragmentFeatureFlag`, `TestStaticNamePrefix` |

## Suggested reading order

1. **API:** `gateway_parameters_types.go` (`BootstrapOverlay`), `conditions.go`.
2. **Merge engine:** `bootstrapoverlay/apply.go`, then `merge.go`, `managed.go`,
   `validation.go`.
3. **Deployer:** `PostProcessObjectsWithReport` in
   `pkg/kgateway/deployer/gateway_parameters.go`, then `ApplyBootstrapOverlays`,
   `BootstrapMountProblem`, `WriteValidationInputs`, `ReserveServicePorts`,
   and `bootstrapAppliedCondition` in `bootstrap_overlays.go`.
4. **Validator:** `pkg/validator/bootstrap.go`, `cache.go`, `factory.go`.
5. **Reconciler:** `gw_controller.go`: the error branches in `Reconcile`,
   `applyGatewayConditions`, and the watches in `NewGatewayReconciler`. Then
   `deployerConditions` in `pkg/reports/gateway_parameters.go`, where the status
   writer applies the conditions.
6. **Pod side:** `pkg/envoyinit/run.go` (`addSystemCASecret`) and
   `internal/envoyinit/pkg/locality`.
7. **Feedback loop:** `krtcollections/validation_bootstraps.go`,
   `pluginsdk/ir/validation_bootstrap.go`, `NewGatewayIndex` in
   `krtcollections/policy.go`, `irtranslator/gateway_validator.go`,
   `validate/gateway.go`.
8. **xDS delivery:** `krtcollections/pods.go` and `uniqueclients.go`, then
   `proxy_syncer/bootstrap_coverage.go`, `perclient.go` and `publish_gate.go`.
