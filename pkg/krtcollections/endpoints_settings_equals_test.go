package krtcollections

import (
	"testing"

	"github.com/kgateway-dev/kgateway/v2/test/testutils/equalstest"
)

func TestEndpointsSettingsEquals(t *testing.T) {
	equalstest.Run(t,
		func() EndpointsSettings { return EndpointsSettings{EnableAutoMtls: true} },
		EndpointsSettings.Equals,
		[]equalstest.Case[EndpointsSettings]{{Field: "EnableAutoMtls", Mutate: func(s *EndpointsSettings) { s.EnableAutoMtls = false }}},
		nil,
	)
}
