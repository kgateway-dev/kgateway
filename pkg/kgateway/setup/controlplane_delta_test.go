package setup

import (
	"context"
	"net"
	"testing"
	"time"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	discoveryv3 "github.com/envoyproxy/go-control-plane/envoy/service/discovery/v3"
	envoytypes "github.com/envoyproxy/go-control-plane/pkg/cache/types"
	envoycache "github.com/envoyproxy/go-control-plane/pkg/cache/v3"
	envoyresource "github.com/envoyproxy/go-control-plane/pkg/resource/v3"
	xdsserver "github.com/envoyproxy/go-control-plane/pkg/server/v3"
	"github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/xds"
)

// TestControlPlaneServesSotWAndDeltaTogether connects one proxy of each kind
// to the same control plane: both get the published clusters, and a change
// reaches the delta proxy as that cluster alone.
func TestControlPlaneServesSotWAndDeltaTogether(t *testing.T) {
	g := gomega.NewWithT(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	g.Expect(err).NotTo(gomega.HaveOccurred())
	cache := NewControlPlane(ctx, lis, xdsserver.CallbackFuncs{}, nil, false, nil, true, true)

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	g.Expect(err).NotTo(gomega.HaveOccurred())
	t.Cleanup(func() { conn.Close() })
	ads := discoveryv3.NewAggregatedDiscoveryServiceClient(conn)

	const role = "kgateway-kube-gateway-api~ns~gw"
	node := &envoycorev3.Node{
		Id:       "gw-pod.ns",
		Metadata: &structpb.Struct{Fields: map[string]*structpb.Value{xds.RoleKey: structpb.NewStringValue(role)}},
	}
	publish := func(version string, clusters ...string) {
		var items []envoytypes.Resource
		for _, name := range clusters {
			items = append(items, &envoyclusterv3.Cluster{Name: name, ClusterDiscoveryType: &envoyclusterv3.Cluster_Type{Type: envoyclusterv3.Cluster_STATIC}})
		}
		snap, err := envoycache.NewSnapshot(version, map[envoyresource.Type][]envoytypes.Resource{envoyresource.ClusterType: items})
		g.Expect(err).NotTo(gomega.HaveOccurred())
		g.Expect(cache.SetSnapshot(ctx, role, snap)).To(gomega.Succeed())
	}
	publish("1", "a", "b")

	sotw, err := ads.StreamAggregatedResources(ctx)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(sotw.Send(&discoveryv3.DiscoveryRequest{Node: node, TypeUrl: envoyresource.ClusterType})).To(gomega.Succeed())
	delta, err := ads.DeltaAggregatedResources(ctx)
	g.Expect(err).NotTo(gomega.HaveOccurred())
	g.Expect(delta.Send(&discoveryv3.DeltaDiscoveryRequest{Node: node, TypeUrl: envoyresource.ClusterType})).To(gomega.Succeed())

	sotwResp := recvWithin(t, sotw.Recv)
	g.Expect(sotwResp.GetResources()).To(gomega.HaveLen(2), "the SotW proxy gets every cluster")
	deltaResp := recvWithin(t, delta.Recv)
	g.Expect(deltaResp.GetResources()).To(gomega.HaveLen(2), "the delta proxy gets every cluster")
	g.Expect(sotw.Send(&discoveryv3.DiscoveryRequest{TypeUrl: envoyresource.ClusterType, VersionInfo: sotwResp.GetVersionInfo(), ResponseNonce: sotwResp.GetNonce()})).To(gomega.Succeed())
	g.Expect(delta.Send(&discoveryv3.DeltaDiscoveryRequest{TypeUrl: envoyresource.ClusterType, ResponseNonce: deltaResp.GetNonce()})).To(gomega.Succeed())

	publish("2", "a", "c")
	sotwResp = recvWithin(t, sotw.Recv)
	g.Expect(sotwResp.GetResources()).To(gomega.HaveLen(2), "SotW resends the whole type")
	deltaResp = recvWithin(t, delta.Recv)
	g.Expect(deltaResp.GetResources()).To(gomega.HaveLen(1), "delta sends only the new cluster")
	g.Expect(deltaResp.GetResources()[0].GetName()).To(gomega.Equal("c"))
	g.Expect(deltaResp.GetRemovedResources()).To(gomega.Equal([]string{"b"}))
}

func recvWithin[T any](t *testing.T, recv func() (T, error)) T {
	t.Helper()
	type result struct {
		v   T
		err error
	}
	ch := make(chan result, 1)
	go func() {
		v, err := recv()
		ch <- result{v, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatal(r.err)
		}
		return r.v
	case <-time.After(10 * time.Second):
		t.Fatal("no response")
	}
	var zero T
	return zero
}
