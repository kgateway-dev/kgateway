package annotations

const (
	// RouteTable is the annotation that, when set to "true" on an HTTPRoute, records
	// the route in the controller's route table while the route table mode is
	// ANNOTATED. Routes that the annotated route delegates to are recorded as well.
	RouteTable = "kgateway.dev/route-table"
)
