package istio

import (
	"testing"

	"github.com/kgateway-dev/kgateway/v2/test/testutils/equalstest"
)

func TestIstioSettingsEquals(t *testing.T) {
	equalstest.Run(t,
		func() IstioSettings { return IstioSettings{EnableAutoMtls: true} },
		func(a, b IstioSettings) bool { return a.Equals(b) },
		[]equalstest.Case[IstioSettings]{{Field: "EnableAutoMtls", Mutate: func(s *IstioSettings) { s.EnableAutoMtls = false }}},
		nil,
	)
}
