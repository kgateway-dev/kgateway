package conditions

const (

	// This condition indicates whether a route has generated some
	// configuration that will soon be ready in the underlying data plane.
	KgatewayConditionProgrammed = "kgateway.dev/Programmed"

	// This reason is used with the "kgateway.dev/Programmed" condition when
	// the condition is true.
	KgatewayReasonProgrammed = "Programmed"

	// This reason is used with the "kgateway.dev/Programmed" condition when
	// the condition is true, but a route rule's sessionPersistence sets an
	// absoluteTimeout that has no effect: it only applies to Cookie sessions
	// with a Permanent cookie lifetimeType. The route is still programmed,
	// without a session lifetime.
	KgatewayReasonSessionPersistenceAbsoluteTimeoutIgnored = "SessionPersistenceAbsoluteTimeoutIgnored"

	// This reason is used with the "kgateway.dev/Programmed" condition when
	// the condition is true, but a route rule's sessionPersistence is
	// overridden by the sessionPersistence of a BackendConfigPolicy attached
	// to one or more of the rule's backends. The route is still programmed,
	// with the BackendConfigPolicy's session persistence for those backends.
	KgatewayReasonSessionPersistenceOverridden = "SessionPersistenceOverridden"

	// This condition on a Gateway reports whether its proxy uses a bootstrap with the
	// bootstrap overlay applied. It is set only when the GatewayParameters of the
	// Gateway or its GatewayClass have a bootstrap overlay.
	KgatewayConditionBootstrapApplied = "kgateway.dev/BootstrapApplied"

	// This reason is used with "kgateway.dev/BootstrapApplied" when the condition
	// is true and the overlay sets no path kgateway manages.
	KgatewayReasonBootstrapApplied = "Applied"

	// This reason is used with "kgateway.dev/BootstrapApplied" when the condition
	// is true, KGW_BOOTSTRAP_OVERLAY_MANAGED_PATHS is WARN, and the overlay sets one or
	// more paths kgateway manages. They are applied as written. The message lists them.
	KgatewayReasonBootstrapManagedPathsOverridden = "ManagedPathsOverridden"

	// This reason is used with "kgateway.dev/BootstrapApplied" when the condition
	// is true, KGW_BOOTSTRAP_OVERLAY_MANAGED_PATHS is PRUNE, and the overlay sets one or
	// more paths kgateway manages. They are ignored and the rest of the overlay is
	// applied. The message lists them.
	KgatewayReasonBootstrapPathsIgnored = "PathsIgnored"

	// This reason is used with "kgateway.dev/BootstrapApplied" when the condition
	// is false because KGW_BOOTSTRAP_OVERLAY_MANAGED_PATHS is REJECT and the overlay sets
	// one or more paths kgateway manages. The message lists them.
	KgatewayReasonBootstrapPathsDenied = "PathsDenied"

	// This reason is used with "kgateway.dev/BootstrapApplied" when the condition
	// is false because kgateway could not produce a merged bootstrap it can deploy.
	// None of the Gateway's objects change. The message describes the error.
	KgatewayReasonBootstrapValidationFailed = "ValidationFailed"

	// This reason is used with "kgateway.dev/BootstrapApplied" when the condition
	// is false because the proxy does not read its bootstrap from the generated
	// bootstrap ConfigMap. A deploymentOverlay, or the proxy container's env or volume
	// mounts, can cause this. The message says which mount or env setting causes it.
	KgatewayReasonBootstrapNotMounted = "BootstrapNotMounted"
)
