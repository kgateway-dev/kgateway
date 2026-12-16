package routetable

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"k8s.io/apimachinery/pkg/types"

	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

const (
	// InstallLabel is set on every RouteTableRecord. Its value is the namespace of the
	// controller that wrote the record. Several installs can run in one cluster with
	// the same controller name, so the namespace tells them apart.
	InstallLabel = "kgateway.dev/route-table-install"

	// ManagedByLabel and ManagedByValue mark the record as written by the controller.
	ManagedByLabel = "app.kubernetes.io/managed-by"
	ManagedByValue = "kgateway"

	// A name is a DNS subdomain of at most 253 characters: the route name, cut to
	// maxRouteNameLength, a dash, and nameHashLength hex characters.
	nameHashLength     = 16
	maxRouteNameLength = 253 - 1 - nameHashLength
)

// recordName returns the name of the record for one route on one Gateway. The record
// is in the route's namespace, so the namespace is not part of the name. The hash
// keeps apart the records of different installs, Gateways and route kinds.
func recordName(installNamespace string, gateway types.NamespacedName, route ir.RouteTableObjectRef) string {
	hash := sha256.New()
	for _, part := range []string{installNamespace, gateway.Namespace, gateway.Name, route.Group, route.Kind, route.Name} {
		hash.Write([]byte(part))
		hash.Write([]byte{0})
	}
	suffix := hex.EncodeToString(hash.Sum(nil))[:nameHashLength]

	// A name cut at a "." or "-" would not be a valid DNS subdomain label.
	name := route.Name
	if len(name) > maxRouteNameLength {
		name = strings.TrimRight(name[:maxRouteNameLength], ".-")
	}
	return name + "-" + suffix
}

func recordLabels(installNamespace string) map[string]string {
	return map[string]string{
		InstallLabel:   installNamespace,
		ManagedByLabel: ManagedByValue,
	}
}
