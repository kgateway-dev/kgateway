package ir

import (
	"reflect"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPodValidationInputsHash(t *testing.T) {
	base := &PodValidationInputs{RuntimeLayersDigest: "earlier", Ports: []uint32{8082, 9091}}

	// Hash uses every field. When this fails, add the new field to Hash and to the
	// cases below.
	require.Equal(t, 2, reflect.TypeFor[PodValidationInputs]().NumField(), "Hash covers RuntimeLayersDigest and Ports")

	// Inputs that are equal have the same hash. Nil ports and empty ports are equal.
	assert.Equal(t, base.Hash(), (&PodValidationInputs{RuntimeLayersDigest: "earlier", Ports: []uint32{8082, 9091}}).Hash())
	assert.Equal(t, (&PodValidationInputs{}).Hash(), (&PodValidationInputs{Ports: []uint32{}}).Hash())

	// Inputs that are not equal have different hashes.
	different := map[string]*PodValidationInputs{
		"another digest":         {RuntimeLayersDigest: "later", Ports: []uint32{8082, 9091}},
		"no digest":              {Ports: []uint32{8082, 9091}},
		"another port":           {RuntimeLayersDigest: "earlier", Ports: []uint32{8082, 9092}},
		"an added port":          {RuntimeLayersDigest: "earlier", Ports: []uint32{8082, 9091, 19000}},
		"no ports":               {RuntimeLayersDigest: "earlier"},
		"ports in another order": {RuntimeLayersDigest: "earlier", Ports: []uint32{9091, 8082}},
	}
	for name, in := range different {
		t.Run(name, func(t *testing.T) {
			require.False(t, base.Equals(in), "the case should not equal the base")
			assert.NotEqual(t, base.Hash(), in.Hash())
		})
	}

	// A nil receiver has the hash 0.
	var none *PodValidationInputs
	assert.Zero(t, none.Hash())
}

func TestUniquelyConnectedClientKeyedByValidationInputs(t *testing.T) {
	client := NewUniquelyConnectedClient("kgateway-kube-gateway-api~ns~gw", "ns", map[string]string{"pod-template-hash": "a"}, PodLocality{Zone: "z"})

	// A client without validation inputs is returned unchanged.
	assert.True(t, client.Equals(client.KeyedByValidationInputs()), "a client without validation inputs should be unchanged")

	// With validation inputs, the resource name gets a last segment with their hash.
	client.ValidationInputs = &PodValidationInputs{RuntimeLayersDigest: "earlier", Ports: []uint32{8082}}
	keyed := client.KeyedByValidationInputs()
	assert.Equal(t, client.ResourceName()+KeyDelimiter+strconv.FormatUint(client.ValidationInputs.Hash(), 10), keyed.ResourceName())

	// No other field changes.
	restored := keyed
	restored.resourceName = client.resourceName
	assert.True(t, client.Equals(restored), "only the resource name should change")

	// Clients that differ only in their validation inputs get different resource names.
	later := client
	later.ValidationInputs = &PodValidationInputs{RuntimeLayersDigest: "later", Ports: []uint32{8082}}
	assert.NotEqual(t, keyed.ResourceName(), later.KeyedByValidationInputs().ResourceName())
}
