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

	tests := []struct {
		name  string
		set   bool
		value string
		want  bool
	}{
		{name: "unset returns false", set: false, want: false},
		{name: "truthy value returns true", set: true, value: "true", want: true},
		{name: "non-truthy value returns false", set: true, value: "false", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set {
				t.Setenv(key, tt.value)
			}
			if got := envutils.IsEnvTruthy(key); got != tt.want {
				t.Errorf("IsEnvTruthy(%q) = %v, want %v", key, got, tt.want)
			}
		})
	}
}

func TestIsEnvDefined(t *testing.T) {
	const key = "KGATEWAY_TEST_ENV_DEFINED"

	tests := []struct {
		name  string
		set   bool
		value string
		want  bool
	}{
		{name: "unset returns false", set: false, want: false},
		{name: "empty value returns false", set: true, value: "", want: false},
		{name: "non-empty value returns true", set: true, value: "configured", want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set {
				t.Setenv(key, tt.value)
			}
			if got := envutils.IsEnvDefined(key); got != tt.want {
				t.Errorf("IsEnvDefined(%q) = %v, want %v", key, got, tt.want)
			}
		})
	}
}

func TestIsEnvTruthyOrDefault(t *testing.T) {
	const key = "KGATEWAY_TEST_ENV_TRUTHY_OR_DEFAULT"

	tests := []struct {
		name       string
		set        bool
		value      string
		defaultVal bool
		want       bool
	}{
		{name: "unset uses default true", set: false, defaultVal: true, want: true},
		{name: "unset uses default false", set: false, defaultVal: false, want: false},
		{name: "set false overrides default true", set: true, value: "false", defaultVal: true, want: false},
		{name: "set empty string overrides default true as false", set: true, value: "", defaultVal: true, want: false},
		{name: "set 1 overrides default false", set: true, value: "1", defaultVal: false, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set {
				t.Setenv(key, tt.value)
			}
			if got := envutils.IsEnvTruthyOrDefault(key, tt.defaultVal); got != tt.want {
				t.Errorf("IsEnvTruthyOrDefault(%q, %v) = %v, want %v", key, tt.defaultVal, got, tt.want)
			}
		})
	}
}

func TestGetOrDefault(t *testing.T) {
	const key = "KGATEWAY_TEST_GET_OR_DEFAULT"

	tests := []struct {
		name       string
		set        bool
		value      string
		fallback   string
		allowEmpty bool
		want       string
	}{
		{name: "unset returns fallback", set: false, fallback: "fallback", allowEmpty: false, want: "fallback"},
		{name: "empty value returns fallback when allowEmpty is false", set: true, value: "", fallback: "fallback", allowEmpty: false, want: "fallback"},
		{name: "empty value is returned when allowEmpty is true", set: true, value: "", fallback: "fallback", allowEmpty: true, want: ""},
		{name: "non-empty value overrides fallback", set: true, value: "custom", fallback: "fallback", allowEmpty: false, want: "custom"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set {
				t.Setenv(key, tt.value)
			}
			if got := envutils.GetOrDefault(key, tt.fallback, tt.allowEmpty); got != tt.want {
				t.Errorf("GetOrDefault(%q, %q, %v) = %q, want %q", key, tt.fallback, tt.allowEmpty, got, tt.want)
			}
		})
	}
}

func TestLookupOrDefault(t *testing.T) {
	const key = "KGATEWAY_TEST_LOOKUP_OR_DEFAULT"

	tests := []struct {
		name     string
		set      bool
		value    string
		fallback string
		wantVal  string
		wantOK   bool
	}{
		{name: "unset returns fallback and false", set: false, fallback: "fallback", wantVal: "fallback", wantOK: false},
		{name: "set empty string returns empty string and true", set: true, value: "", fallback: "fallback", wantVal: "", wantOK: true},
		{name: "set value returns value and true", set: true, value: "value", fallback: "fallback", wantVal: "value", wantOK: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set {
				t.Setenv(key, tt.value)
			}
			got, ok := envutils.LookupOrDefault(key, tt.fallback)
			if got != tt.wantVal || ok != tt.wantOK {
				t.Errorf("LookupOrDefault(%q, %q) = (%q, %v), want (%q, %v)", key, tt.fallback, got, ok, tt.wantVal, tt.wantOK)
			}
		})
	}
}
