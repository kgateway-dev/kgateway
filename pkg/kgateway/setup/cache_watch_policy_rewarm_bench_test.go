package setup

import (
	"strconv"
	"testing"
)

// BenchmarkRewarmDone measures clearing one response's marks with the reverse
// index. State setup is excluded.
func BenchmarkRewarmDone(b *testing.B) {
	const assignments = 1024

	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		st := &streamState{
			rewarm:         make(map[string]struct{}, assignments),
			rewarmBy:       make(map[string]string, assignments),
			rewarmClusters: make(map[string]map[string]struct{}, assignments),
		}
		endpoints := make([]string, assignments)
		for n := range assignments {
			endpoint := "endpoint-" + strconv.Itoa(n)
			cluster := "cluster-" + strconv.Itoa(n)
			endpoints[n] = endpoint
			st.rewarm[endpoint] = struct{}{}
			st.rewarmBy[cluster] = endpoint
			st.rewarmClusters[endpoint] = map[string]struct{}{cluster: {}}
		}
		b.StartTimer()

		for _, endpoint := range endpoints {
			st.rewarmDone(endpoint)
		}
	}
	b.ReportMetric(float64(assignments), "assignments/op")
}
