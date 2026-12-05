package envutils_test

import (
	"testing"

	"github.com/kgateway-dev/kgateway/v2/pkg/utils/envutils"
)

func TestIsTruthyValue(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  bool
	}{
		{name: "1", value: "1", want: true},
		{name: "lowercase t", value: "t", want: true},
		{name: "uppercase T", value: "T", want: true},
		{name: "lowercase true", value: "true", want: true},
		{name: "uppercase TRUE", value: "TRUE", want: true},
		{name: "title True", value: "True", want: true},
		{name: "0", value: "0", want: false},
		{name: "lowercase false", value: "false", want: false},
		{name: "uppercase FALSE", value: "FALSE", want: false},
		{name: "empty string", value: "", want: false},
		{name: "invalid string", value: "yes", want: false},
		{name: "whitespace", value: " true ", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := envutils.IsTruthyValue(tt.value); got != tt.want {
				t.Errorf("IsTruthyValue(%q) = %v, want %v", tt.value, got, tt.want)
			}
		})
	}
}

func TestIsEnvTruthy(t *testing.T) {
	const key = "KGATEWAY_TEST_ENV_TRUTHY"

	t.Run("unset returns false", func(t *testing.T) {
		if envutils.IsEnvTruthy(key) {
			t.Errorf("IsEnvTruthy(%q) = true for unset var, want false", key)
		}
	})

	t.Run("truthy value returns true", func(t *testing.T) {
		t.Setenv(key, "true")
		if !envutils.IsEnvTruthy(key) {
			t.Errorf("IsEnvTruthy(%q) = false, want true", key)
		}
	})

	t.Run("non-truthy value returns false", func(t *testing.T) {
		t.Setenv(key, "false")
		if envutils.IsEnvTruthy(key) {
			t.Errorf("IsEnvTruthy(%q) = true, want false", key)
		}
	})
}

func TestIsEnvDefined(t *testing.T) {
	const key = "KGATEWAY_TEST_ENV_DEFINED"

	t.Run("unset returns false", func(t *testing.T) {
		if envutils.IsEnvDefined(key) {
			t.Errorf("IsEnvDefined(%q) = true for unset var, want false", key)
		}
	})

	t.Run("empty value returns false", func(t *testing.T) {
		t.Setenv(key, "")
		if envutils.IsEnvDefined(key) {
			t.Errorf("IsEnvDefined(%q) = true for empty var, want false", key)
		}
	})

	t.Run("non-empty value returns true", func(t *testing.T) {
		t.Setenv(key, "configured")
		if !envutils.IsEnvDefined(key) {
			t.Errorf("IsEnvDefined(%q) = false, want true", key)
		}
	})
}

func TestIsEnvTruthyOrDefault(t *testing.T) {
	const key = "KGATEWAY_TEST_ENV_TRUTHY_OR_DEFAULT"

	t.Run("unset uses default true", func(t *testing.T) {
		if !envutils.IsEnvTruthyOrDefault(key, true) {
			t.Errorf("IsEnvTruthyOrDefault(%q, true) = false, want true", key)
		}
	})

	t.Run("unset uses default false", func(t *testing.T) {
		if envutils.IsEnvTruthyOrDefault(key, false) {
			t.Errorf("IsEnvTruthyOrDefault(%q, false) = true, want false", key)
		}
	})

	t.Run("set false overrides default true", func(t *testing.T) {
		t.Setenv(key, "false")
		if envutils.IsEnvTruthyOrDefault(key, true) {
			t.Errorf("IsEnvTruthyOrDefault(%q, true) = true when set to false, want false", key)
		}
	})

	t.Run("set empty string overrides default true as false", func(t *testing.T) {
		t.Setenv(key, "")
		if envutils.IsEnvTruthyOrDefault(key, true) {
			t.Errorf("IsEnvTruthyOrDefault(%q, true) = true when set to empty string, want false", key)
		}
	})

	t.Run("set 1 overrides default false", func(t *testing.T) {
		t.Setenv(key, "1")
		if !envutils.IsEnvTruthyOrDefault(key, false) {
			t.Errorf("IsEnvTruthyOrDefault(%q, false) = false when set to 1, want true", key)
		}
	})
}

func TestGetOrDefault(t *testing.T) {
	const key = "KGATEWAY_TEST_GET_OR_DEFAULT"

	t.Run("unset returns fallback", func(t *testing.T) {
		if got := envutils.GetOrDefault(key, "fallback", false); got != "fallback" {
			t.Errorf("GetOrDefault() = %q, want %q", got, "fallback")
		}
	})

	t.Run("empty value returns fallback when allowEmpty is false", func(t *testing.T) {
		t.Setenv(key, "")
		if got := envutils.GetOrDefault(key, "fallback", false); got != "fallback" {
			t.Errorf("GetOrDefault() = %q, want %q", got, "fallback")
		}
	})

	t.Run("empty value is returned when allowEmpty is true", func(t *testing.T) {
		t.Setenv(key, "")
		if got := envutils.GetOrDefault(key, "fallback", true); got != "" {
			t.Errorf("GetOrDefault() = %q, want %q", got, "")
		}
	})

	t.Run("non-empty value overrides fallback", func(t *testing.T) {
		t.Setenv(key, "custom")
		if got := envutils.GetOrDefault(key, "fallback", false); got != "custom" {
			t.Errorf("GetOrDefault() = %q, want %q", got, "custom")
		}
	})
}

func TestLookupOrDefault(t *testing.T) {
	const key = "KGATEWAY_TEST_LOOKUP_OR_DEFAULT"

	t.Run("unset returns fallback and false", func(t *testing.T) {
		got, ok := envutils.LookupOrDefault(key, "fallback")
		if got != "fallback" || ok {
			t.Errorf("LookupOrDefault() = (%q, %v), want (%q, false)", got, ok, "fallback")
		}
	})

	t.Run("set empty string returns empty string and true", func(t *testing.T) {
		t.Setenv(key, "")
		got, ok := envutils.LookupOrDefault(key, "fallback")
		if got != "" || !ok {
			t.Errorf("LookupOrDefault() = (%q, %v), want (%q, true)", got, ok, "")
		}
	})

	t.Run("set value returns value and true", func(t *testing.T) {
		t.Setenv(key, "value")
		got, ok := envutils.LookupOrDefault(key, "fallback")
		if got != "value" || !ok {
			t.Errorf("LookupOrDefault() = (%q, %v), want (%q, true)", got, ok, "value")
		}
	})
}
