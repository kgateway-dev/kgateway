package setup

import (
	"strconv"
	"testing"
)

// BenchmarkRewarmDone compares one response's mark-clearing work for the
// previous full-map scan and the reverse index. State setup is excluded.
func BenchmarkRewarmDone(b *testing.B) {
	const assignments = 1024

	for _, indexed := range []bool{false, true} {
		name := "linear-scan"
		if indexed {
			name = "reverse-index"
		}
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				st := &streamState{
					rewarm:   make(map[string]struct{}, assignments),
					rewarmBy: make(map[string]string, assignments),
				}
				if indexed {
					st.rewarmClusters = make(map[string]map[string]struct{}, assignments)
				}
				endpoints := make([]string, assignments)
				for n := range assignments {
					endpoint := "endpoint-" + strconv.Itoa(n)
					cluster := "cluster-" + strconv.Itoa(n)
					endpoints[n] = endpoint
					st.rewarm[endpoint] = struct{}{}
					st.rewarmBy[cluster] = endpoint
					if indexed {
						st.rewarmClusters[endpoint] = map[string]struct{}{cluster: {}}
					}
				}
				b.StartTimer()

				for _, endpoint := range endpoints {
					if indexed {
						st.rewarmDone(endpoint)
					} else {
						legacyRewarmDone(st, endpoint)
					}
				}
			}
			b.ReportMetric(float64(assignments), "assignments/op")
		})
	}
}

// legacyRewarmDone is the full-map scan used before the reverse index.
func legacyRewarmDone(st *streamState, endpoints string) {
	delete(st.rewarm, endpoints)
	for cluster, name := range st.rewarmBy {
		if name == endpoints {
			delete(st.rewarmBy, cluster)
		}
	}
}
