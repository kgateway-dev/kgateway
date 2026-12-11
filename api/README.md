# APIs for kgateway

This directory contains Go types for kgateway APIs & custom resources.

## Adding a new API / CRD

These are the steps required to add a new CRD to be used in the Kubernetes Gateway integration:

1. If creating a new API version (e.g. `v1`, `v2alpha1`), create a directory for it with a `doc.go` carrying the `// +kubebuilder:object:generate=true` and `groupName` markers, and add the version to `VERSIONS` in [hack/generate.sh](/hack/generate.sh). RBAC rules go in `+kubebuilder:rbac` markers on the package, not on a type.
2. Create a `_types.go` file in the API version directory, following [gateway_parameters_types.go](/api/v1alpha1/kgateway/gateway_parameters_types.go): a struct for the resource (metadata, `Spec`, `Status`) and one for its list.
3. Run `make generated-code`. [hack/generate.sh](/hack/generate.sh) writes the deepcopy and register files next to the types, the CRDs into [install/helm/kgateway-crds/templates](/install/helm/kgateway-crds/templates), the RBAC role, and the clientset under [pkg/client](/pkg/client).
4. Register the CRD with the API client, the fake client and the test CRD list. `TestEveryKgatewayCRDIsRegistered` in [pkg/apiclient/fake](/pkg/apiclient/fake/registration_test.go) fails and names each place you missed.

## API guidelines
kube-api-linter (`make analyze`) enforces the optional/required markers, `omitempty` rules and most field conventions. On top of that:
- Document each field, including its default value.
- Prefer pointers for optional fields unless the zero value is never meaningful or the field has a `+kubebuilder:default`.
- Avoid slices of pointers (`[]string`, not `[]*string`). See https://github.com/kubernetes/code-generator/issues/166
- Durations use `metav1.Duration` with CEL rules for the allowed range.
- For constraints across a group of fields, use `+kubebuilder:validation:AtLeastOneOf` or `+kubebuilder:validation:ExactlyOneOf` rather than hand-written CEL.

### Replicating Gateway API policies in TrafficPolicy API

Gateway API policies may be replicated as a part of the TrafficPolicy API to enable policy attachment at different levels in the config hierarchy, such as at the Gateway, Gateway's listener, or route level. The following guidelines should be considered when doing so:
- When the Gateway API types are considered sufficient to meet the requirements, they can be embedded as is in the TrafficPolicy API. TrafficPolicy's `cors` is an example where the Gateway API type `HTTPCORSFilter` is embedded directly.
- When embedding the Gateway API type, it is important to consider whether the type is marked as `<gateway:experimental>`, as experimental types may introduce breaking changes and should be noted similarly in the TrafficPolicy API. It is discouraged to embed experimental types in the TrafficPolicy API. However, if there is a breaking change in the Gateway API type, it is recommended to replicate the previous version of that type into the TrafficPolicy API and not propagate the breaking change to the TrafficPolicy API.
- When the Gateway API types are not sufficient and a more advanced API is required, a new type should be created in the TrafficPolicy API instead of embedding the Gateway API type. TrafficPolicy's `retry` and `timeouts` are examples that define new types instead of reusing the `HTTPRouteRetry` and `HTTPRouteTimeouts` types from the Gateway API.

