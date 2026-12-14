package downward_test

import (
	"testing"

	. "github.com/onsi/gomega"

	. "github.com/kgateway-dev/kgateway/v2/internal/envoyinit/pkg/downward"
)

func TestDownward(t *testing.T) {
	var data map[string][]byte
	var errors map[string]error
	var env map[string]string

	reader := func(what string) ([]byte, error) {
		if errors[what] != nil {
			return nil, errors[what]
		}
		return data[what], nil
	}
	envreader := func(what string) string { return env[what] }

	beforeEach := func() {
		data = map[string][]byte{}
		errors = map[string]error{}
		env = map[string]string{}
	}

	t.Run("should retrieve labels", func(t *testing.T) {
		g := NewWithT(t)
		beforeEach()
		data["labels"] = []byte(`
		kgateway="kgateway.dev"

		`)

		res := RetrieveDownwardAPIFrom(reader, envreader)
		g.Expect(res.PodLabels()).To(HaveKeyWithValue("kgateway", "kgateway.dev"))
	})

	t.Run("should ignore bad labels", func(t *testing.T) {
		g := NewWithT(t)
		beforeEach()
		data["labels"] = []byte(`
		 bad label...
		not=quoted
		`)

		res := RetrieveDownwardAPIFrom(reader, envreader)
		g.Expect(res.PodLabels()).To(BeEmpty())
	})

	t.Run("should retrieve annotations", func(t *testing.T) {
		g := NewWithT(t)
		beforeEach()
		data["annotations"] = []byte(`
		kgateway="kgateway.dev"

		`)

		res := RetrieveDownwardAPIFrom(reader, envreader)
		g.Expect(res.PodAnnotations()).To(HaveKeyWithValue("kgateway", "kgateway.dev"))
	})

	t.Run("should env vars", func(t *testing.T) {
		g := NewWithT(t)
		beforeEach()
		env["POD_IP"] = "1.2.3.4"
		env["POD_NAME"] = "greatname"
		env["POD_NAMESPACE"] = "namespace"
		env["POD_UID"] = "uid"
		env["POD_SVCACCNT"] = "svcaccount"
		env["NODE_NAME"] = "nodename"
		env["NODE_IP"] = "5.4.3.2"

		test := func(d DownwardAPI) {
			m := map[string]func() string{
				"POD_IP":        d.PodIp,
				"POD_NAME":      d.PodName,
				"POD_NAMESPACE": d.PodNamespace,
				"POD_UID":       d.PodUID,
				"POD_SVCACCNT":  d.PodSvcAccount,
				"NODE_NAME":     d.NodeName,
				"NODE_IP":       d.NodeIp,
			}
			for k, v := range m {
				g.Expect(env[k]).To(Equal(v()))
			}
		}

		res := RetrieveDownwardAPIFrom(reader, envreader)
		test(res)
	})

	t.Run("should detect when var is needed", func(t *testing.T) {
		g := NewWithT(t)
		beforeEach()
		var downward TestWhichIsNeedDownwardAPI

		expectSet(g, &downward.IsNodeIp, downward.NodeIp)
		expectSet(g, &downward.IsNodeName, downward.NodeName)

		expectSet(g, &downward.IsPodIp, downward.PodIp)
		expectSet(g, &downward.IsPodName, downward.PodName)
		expectSet(g, &downward.IsPodNamespace, downward.PodNamespace)
		expectSet(g, &downward.IsPodSvcAccount, downward.PodSvcAccount)
		expectSet(g, &downward.IsPodUID, downward.PodUID)
		expectSetMap(g, &downward.IsPodLabels, downward.PodLabels)
		expectSetMap(g, &downward.IsPodAnnotations, downward.PodAnnotations)
	})
}

func expectSet(g Gomega, b *bool, getfunc func() string) {
	g.Expect(*b).To(BeFalse())
	getfunc()
	g.Expect(*b).To(BeTrue())
}

func expectSetMap(g Gomega, b *bool, getfunc func() map[string]string) {
	g.Expect(*b).To(BeFalse())
	getfunc()
	g.Expect(*b).To(BeTrue())
}
