package listener

import (
	"testing"

	"github.com/stretchr/testify/assert"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	"github.com/kgateway-dev/kgateway/v2/pkg/pluginsdk/ir"
)

func TestLessSpecificHostname(t *testing.T) {
	tests := []struct {
		hostname string
		want     []string
	}{
		{hostname: "a.b.example.com", want: []string{"*.b.example.com", "*.example.com", "*.com", ""}},
		{hostname: "*.example.com", want: []string{"*.com", ""}},
		{hostname: "localhost", want: []string{""}},
		// The catch-all hostname of a route without hostnames.
		{hostname: "*", want: []string{""}},
		{hostname: ""},
	}
	for _, tt := range tests {
		t.Run(tt.hostname, func(t *testing.T) {
			var got []string
			for h, ok := lessSpecificHostname(tt.hostname); ok; h, ok = lessSpecificHostname(h) {
				got = append(got, h)
			}
			assert.Equal(t, tt.want, got, "hostnames covering %q, most specific first", tt.hostname)
		})
	}
}

func TestPortHostnames(t *testing.T) {
	portTestListeners := func(hostnames ...string) []portListener {
		var listeners []portListener
		for _, hostname := range hostnames {
			l := ir.Listener{Listener: gwv1.Listener{Name: gwv1.SectionName(hostname)}}
			if hostname != "" {
				l.Hostname = new(gwv1.Hostname(hostname))
			}
			listeners = append(listeners, portListener{name: "listener " + hostname, listener: l})
		}
		return listeners
	}
	listeners := portTestListeners("", "*.example.com", "a.example.com", "*.b.example.com", "other.org")
	hostnames := newPortHostnames(listeners)

	owners := map[string]string{
		"a.example.com":     "a.example.com",
		"c.example.com":     "*.example.com",
		"x.b.example.com":   "*.b.example.com",
		"x.y.b.example.com": "*.b.example.com",
		"b.example.com":     "*.example.com",
		"*.b.example.com":   "*.b.example.com",
		"*.c.example.com":   "*.example.com",
		// A wildcard does not cover its apex, nor a domain that only ends like it.
		"example.com":     "",
		"a.myexample.com": "",
		"*.org":           "",
		"*":               "",
	}
	for hostname, want := range owners {
		owner := hostnames.owner(hostname)
		if assert.NotNil(t, owner, "the listener without a hostname covers %q", hostname) {
			assert.Equal(t, "listener "+want, owner.name, "owner of %q", hostname)
		}
	}
	assert.Nil(t, newPortHostnames(portTestListeners("*.example.com")).owner("other.org"), "no listener covers the hostname")

	// The hostnames each listener answers 421 Misdirected Request for.
	assert.Equal(t, map[string][]string{
		"listener ":              {"*.example.com", "a.example.com", "*.b.example.com", "other.org"},
		"listener *.example.com": {"a.example.com", "*.b.example.com"},
	}, hostnames.moreSpecific, "hostnames of more specific listeners, in listener order")

	wildcard := listeners[1].listener
	assert.True(t, hostnames.ownedByMoreSpecificListener(wildcard, "a.example.com"), "an exact listener owns it")
	assert.True(t, hostnames.ownedByMoreSpecificListener(wildcard, "x.b.example.com"), "a narrower wildcard listener owns it")
	assert.False(t, hostnames.ownedByMoreSpecificListener(wildcard, "c.example.com"), "the listener owns it itself")
	assert.False(t, hostnames.ownedByMoreSpecificListener(wildcard, "*"), "only a less specific listener covers it")
}
