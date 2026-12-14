package downward_test

import (
	"testing"

	. "github.com/onsi/gomega"

	. "github.com/kgateway-dev/kgateway/v2/internal/envoyinit/pkg/downward"
)

type mockDownward struct {
	podName        string
	podNamespace   string
	podIp          string
	podSvcAccount  string
	podUID         string
	nodeName       string
	nodeIp         string
	nodeZone       string
	nodeRegion     string
	nodeSubzone    string
	podLabels      map[string]string
	podAnnotations map[string]string
}

func (di *mockDownward) PodName() string                   { return di.podName }
func (di *mockDownward) PodNamespace() string              { return di.podNamespace }
func (di *mockDownward) PodIp() string                     { return di.podIp }
func (di *mockDownward) PodSvcAccount() string             { return di.podSvcAccount }
func (di *mockDownward) PodUID() string                    { return di.podUID }
func (di *mockDownward) NodeName() string                  { return di.nodeName }
func (di *mockDownward) NodeIp() string                    { return di.nodeIp }
func (di *mockDownward) PodLabels() map[string]string      { return di.podLabels }
func (di *mockDownward) PodAnnotations() map[string]string { return di.podAnnotations }
func (di *mockDownward) NodeZone() string                  { return di.nodeZone }
func (di *mockDownward) NodeRegion() string                { return di.nodeRegion }
func (di *mockDownward) NodeSubzone() string               { return di.nodeSubzone }

func TestTemplate(t *testing.T) {
	setup := func() (Interpolator, *mockDownward) {
		return NewInterpolator(), &mockDownward{
			podLabels:      map[string]string{},
			podAnnotations: map[string]string{},
		}
	}

	t.Run("should interpolate annotations", func(t *testing.T) {
		g := NewWithT(t)
		interpolator, downwardMock := setup()
		downwardMock.podAnnotations["Test"] = "mock"
		s := "{{.PodAnnotations.Test}}"
		err := interpolator.InterpolateString(&s, downwardMock)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(s).To(Equal("mock"))
	})

	t.Run("should interpolate labels", func(t *testing.T) {
		g := NewWithT(t)
		interpolator, downwardMock := setup()
		downwardMock.podLabels["Test"] = "mock"
		s := "{{.PodLabels.Test}}"
		err := interpolator.InterpolateString(&s, downwardMock)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(s).To(Equal("mock"))
	})

	t.Run("should be empty when no label exist", func(t *testing.T) {
		g := NewWithT(t)
		interpolator, downwardMock := setup()
		s := "{{.PodLabels.Test}}"
		err := interpolator.InterpolateString(&s, downwardMock)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(s).To(BeEmpty())
	})

	t.Run("should interpolate podname", func(t *testing.T) {
		g := NewWithT(t)
		interpolator, downwardMock := setup()
		downwardMock.podName = "mock"
		s := "{{.PodName}}"
		err := interpolator.InterpolateString(&s, downwardMock)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(s).To(Equal("mock"))
	})
	t.Run("should missing podname as empty", func(t *testing.T) {
		g := NewWithT(t)
		interpolator, downwardMock := setup()
		s := "{{.PodName}}"
		err := interpolator.InterpolateString(&s, downwardMock)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(s).To(BeEmpty())
	})

	t.Run("should error on bad template", func(t *testing.T) {
		g := NewWithT(t)
		interpolator, downwardMock := setup()
		s := "{{ bad template"
		err := interpolator.InterpolateString(&s, downwardMock)
		g.Expect(err).To(HaveOccurred())
	})

	t.Run("should error on a bad template", func(t *testing.T) {
		g := NewWithT(t)
		interpolator, downwardMock := setup()
		s := "{{ bad template"
		err := interpolator.InterpolateString(&s, downwardMock)
		g.Expect(err).To(HaveOccurred())
	})
}
