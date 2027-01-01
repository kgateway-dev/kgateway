package grpcurl

import (
	"slices"
	"testing"
)

func TestToArgsTarget(t *testing.T) {
	tests := []struct {
		address string
		port    int
		want    string
	}{
		{"gateway.example.com", 443, "gateway.example.com:443"},
		{"192.0.2.1", 443, "192.0.2.1:443"},
		{"2001:db8::1", 443, "[2001:db8::1]:443"},
		{"[2001:db8::1]", 443, "[2001:db8::1]:443"},
		{"[2001:db8::1]:443", 0, "[2001:db8::1]:443"},
	}
	for _, tt := range tests {
		t.Run(tt.address, func(t *testing.T) {
			cmd := NewCommand(WithAddress(tt.address), WithPort(tt.port))
			if got := cmd.ToArgs(); !slices.Equal(got, []string{tt.want}) {
				t.Errorf("ToArgs() = %q, want [%q]", got, tt.want)
			}
		})
	}
}
