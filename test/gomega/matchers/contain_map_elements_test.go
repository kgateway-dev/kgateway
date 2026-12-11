package matchers_test

import (
	"testing"

	. "github.com/onsi/gomega"

	"github.com/kgateway-dev/kgateway/v2/test/gomega/matchers"
)

func TestContainMapElements(t *testing.T) {
	newActual := func() map[string]string {
		return map[string]string{
			"key1": "value1",
			"key2": "value2",
		}
	}

	t.Run("Map contains all Key/Value pairs", func(t *testing.T) {
		tests := []struct {
			name        string
			expectedMap map[string]string
		}{
			{"empty map", map[string]string{}},
			{"nil map", nil},
			{"all values in actual in expected", map[string]string{
				"key1": "value1",
				"key2": "value2",
			}},
			{"some values in actual in expected", map[string]string{
				"key1": "value1",
			}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				g := NewWithT(t)
				g.Expect(newActual()).To(matchers.ContainMapElements(tt.expectedMap))
			})
		}
	})

	t.Run("Map does not contain all Key/Value pairs", func(t *testing.T) {
		tests := []struct {
			name        string
			expectedMap map[string]string
		}{
			{"all values in actual in expected plus non-matching values", map[string]string{
				"key1": "value1",
				"key2": "value2",
				"key3": "value3",
			}},
			{"some values not in actual in expected", map[string]string{
				"key3": "value3",
			}},
			{"key in actual with non-matching value", map[string]string{
				"key1": "value3",
			}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				g := NewWithT(t)
				g.Expect(newActual()).ToNot(matchers.ContainMapElements(tt.expectedMap))
			})
		}
	})

	for _, c := range []struct {
		name   string
		actual map[string]any
	}{
		{"actual is nil", nil},
		{"actual is empty", map[string]any{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Run("never matches when expected is nil", func(t *testing.T) {
				g := NewWithT(t)
				var expected map[string]string = nil
				g.Expect(c.actual).ToNot(matchers.ContainMapElements(expected))
			})
			t.Run("never matches when expected is empty", func(t *testing.T) {
				g := NewWithT(t)
				expected := map[string]string{}
				g.Expect(c.actual).ToNot(matchers.ContainMapElements(expected))
			})
			t.Run("never matches when expected is non-empty", func(t *testing.T) {
				g := NewWithT(t)
				expected := map[string]string{"foo": "bar"}
				g.Expect(c.actual).ToNot(matchers.ContainMapElements(expected))
			})
		})
	}
}

func TestContainsDeepMapElements(t *testing.T) {
	t.Run("Map contains all Key/Value pairs", func(t *testing.T) {
		tests := []struct {
			name        string
			expectedMap map[string]any
		}{
			{"empty map", map[string]any{}},
			{"nil map", nil},
			{"all values in actual in expected", map[string]any{
				"key1": "value1",
				"key2": "value2",
			}},
			{"some values in actual in expected", map[string]any{
				"key1": "value1",
			}},
			{"nested map", map[string]any{
				"key3": map[string]any{
					"key4": "value4",
					"key5": "value5",
				},
			}},
			{"nested map with some of the nested values", map[string]any{
				"key3": map[string]any{
					"key5": "value5",
				},
			}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				g := NewWithT(t)
				actualMap := map[string]any{
					"key1": "value1",
					"key2": "value2",
					"key3": map[string]any{
						"key4": "value4",
						"key5": "value5",
					},
				}

				g.Expect(actualMap).To(matchers.ContainsDeepMapElements(tt.expectedMap))
			})
		}
	})

	for _, c := range []struct {
		name   string
		actual map[string]any
	}{
		{"actual is nil", nil},
		{"actual is empty", map[string]any{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Run("never matches when expected is nil", func(t *testing.T) {
				g := NewWithT(t)
				var expected map[string]any = nil
				g.Expect(c.actual).ToNot(matchers.ContainsDeepMapElements(expected))
			})
			t.Run("never matches when expected is empty", func(t *testing.T) {
				g := NewWithT(t)
				expected := map[string]any{}
				g.Expect(c.actual).ToNot(matchers.ContainsDeepMapElements(expected))
			})
			t.Run("never matches when expected is non-empty", func(t *testing.T) {
				g := NewWithT(t)
				expected := map[string]any{"foo": "bar"}
				g.Expect(c.actual).ToNot(matchers.ContainsDeepMapElements(expected))
			})
		})
	}
}
