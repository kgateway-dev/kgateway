package backendconfigpolicy

import (
	"testing"
	"time"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoyroutev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	envoydnsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/clusters/dns/v3"
	envoycommonv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/load_balancing_policies/common/v3"
	leastrequestv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/load_balancing_policies/least_request/v3"
	maglevv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/load_balancing_policies/maglev/v3"
	randomv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/load_balancing_policies/random/v3"
	ringhashv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/load_balancing_policies/ring_hash/v3"
	roundrobinv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/load_balancing_policies/round_robin/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	"github.com/kgateway-dev/kgateway/v2/api/v1alpha1/kgateway"
	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
)

func TestApplyLoadBalancerConfig(t *testing.T) {
	tests := []struct {
		name     string
		config   *kgateway.LoadBalancer
		cluster  *envoyclusterv3.Cluster
		expected *envoyclusterv3.Cluster
	}{
		{
			name:     "NilConfig",
			config:   nil,
			expected: &envoyclusterv3.Cluster{Name: "test", CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{}},
		},
		{
			name: "HealthyPanicThreshold",
			config: &kgateway.LoadBalancer{
				HealthyPanicThreshold: new(int32(100)),
			},
			expected: &envoyclusterv3.Cluster{
				Name: "test",
				CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{
					HealthyPanicThreshold: &typev3.Percent{
						Value: 100,
					},
				},
			},
		},
		{
			name: "UpdateMergeWindow",
			config: &kgateway.LoadBalancer{
				UpdateMergeWindow: &metav1.Duration{
					Duration: 10 * time.Second,
				},
			},
			expected: &envoyclusterv3.Cluster{
				Name: "test",
				CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{
					UpdateMergeWindow: durationpb.New(10 * time.Second),
				},
			},
		},
		{
			name: "LoadBalancerTypeRandom",
			config: &kgateway.LoadBalancer{
				Random: &kgateway.LoadBalancerRandomConfig{},
			},
			expected: func() *envoyclusterv3.Cluster {
				msg, _ := utils.MessageToAny(&randomv3.Random{
					LocalityLbConfig: localityWeightedLbConfig(),
				})
				return &envoyclusterv3.Cluster{
					Name: "test",
					LoadBalancingPolicy: &envoyclusterv3.LoadBalancingPolicy{
						Policies: []*envoyclusterv3.LoadBalancingPolicy_Policy{{
							TypedExtensionConfig: &envoycorev3.TypedExtensionConfig{
								Name:        "envoy.load_balancing_policies.random",
								TypedConfig: msg,
							},
						}},
					},
					CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
				}
			}(),
		},
		{
			name: "RoundRobin basic config",
			config: &kgateway.LoadBalancer{
				RoundRobin: &kgateway.LoadBalancerRoundRobinConfig{},
			},
			expected: func() *envoyclusterv3.Cluster {
				msg, _ := utils.MessageToAny(&roundrobinv3.RoundRobin{
					LocalityLbConfig: localityWeightedLbConfig(),
				})
				return &envoyclusterv3.Cluster{
					Name: "test",
					LoadBalancingPolicy: &envoyclusterv3.LoadBalancingPolicy{
						Policies: []*envoyclusterv3.LoadBalancingPolicy_Policy{{
							TypedExtensionConfig: &envoycorev3.TypedExtensionConfig{
								Name:        "envoy.load_balancing_policies.round_robin",
								TypedConfig: msg,
							},
						}},
					},
					CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
				}
			}(),
		},
		{
			name: "RoundRobin full config",
			config: &kgateway.LoadBalancer{
				RoundRobin: &kgateway.LoadBalancerRoundRobinConfig{
					SlowStart: &kgateway.SlowStart{
						Window: &metav1.Duration{
							Duration: 10 * time.Second,
						},
						Aggression:       new("1.1"),
						MinWeightPercent: new(int32(10)),
					},
				},
			},
			expected: func() *envoyclusterv3.Cluster {
				rr := &roundrobinv3.RoundRobin{
					SlowStartConfig: &envoycommonv3.SlowStartConfig{
						SlowStartWindow: durationpb.New(10 * time.Second),
						Aggression: &envoycorev3.RuntimeDouble{
							DefaultValue: 1.1,
							RuntimeKey:   "policy.default.slowStart.aggression",
						},
						MinWeightPercent: &typev3.Percent{Value: 10},
					},
					LocalityLbConfig: localityWeightedLbConfig(),
				}
				msg, _ := utils.MessageToAny(rr)
				return &envoyclusterv3.Cluster{
					Name: "test",
					LoadBalancingPolicy: &envoyclusterv3.LoadBalancingPolicy{
						Policies: []*envoyclusterv3.LoadBalancingPolicy_Policy{{
							TypedExtensionConfig: &envoycorev3.TypedExtensionConfig{
								Name:        "envoy.load_balancing_policies.round_robin",
								TypedConfig: msg,
							},
						}},
					},
					CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
				}
			}(),
		},
		{
			name: "LeastRequest basic config",
			config: &kgateway.LoadBalancer{
				LeastRequest: &kgateway.LoadBalancerLeastRequestConfig{
					ChoiceCount: 3,
				},
			},
			expected: func() *envoyclusterv3.Cluster {
				lr := &leastrequestv3.LeastRequest{
					ChoiceCount:      &wrapperspb.UInt32Value{Value: 3},
					LocalityLbConfig: localityWeightedLbConfig(),
				}
				msg, _ := utils.MessageToAny(lr)
				return &envoyclusterv3.Cluster{
					Name: "test",
					LoadBalancingPolicy: &envoyclusterv3.LoadBalancingPolicy{
						Policies: []*envoyclusterv3.LoadBalancingPolicy_Policy{{
							TypedExtensionConfig: &envoycorev3.TypedExtensionConfig{
								Name:        "envoy.load_balancing_policies.least_request",
								TypedConfig: msg,
							},
						}},
					},
					CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
				}
			}(),
		},
		{
			name: "LeastRequest full config",
			config: &kgateway.LoadBalancer{
				LeastRequest: &kgateway.LoadBalancerLeastRequestConfig{
					ChoiceCount: 10,
					SlowStart: &kgateway.SlowStart{
						Window: &metav1.Duration{
							Duration: 10 * time.Second,
						},
						Aggression:       new("1.1"),
						MinWeightPercent: new(int32(10)),
					},
				},
			},
			expected: func() *envoyclusterv3.Cluster {
				lr := &leastrequestv3.LeastRequest{
					ChoiceCount: &wrapperspb.UInt32Value{Value: 10},
					SlowStartConfig: &envoycommonv3.SlowStartConfig{
						SlowStartWindow:  durationpb.New(10 * time.Second),
						Aggression:       &envoycorev3.RuntimeDouble{DefaultValue: 1.1, RuntimeKey: "policy.default.slowStart.aggression"},
						MinWeightPercent: &typev3.Percent{Value: 10},
					},
					LocalityLbConfig: localityWeightedLbConfig(),
				}
				msg, _ := utils.MessageToAny(lr)
				return &envoyclusterv3.Cluster{
					Name: "test",
					LoadBalancingPolicy: &envoyclusterv3.LoadBalancingPolicy{
						Policies: []*envoyclusterv3.LoadBalancingPolicy_Policy{{
							TypedExtensionConfig: &envoycorev3.TypedExtensionConfig{
								Name:        "envoy.load_balancing_policies.least_request",
								TypedConfig: msg,
							},
						}},
					},
					CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
				}
			}(),
		},
		{
			name: "RingHash basic config",
			config: &kgateway.LoadBalancer{
				RingHash: &kgateway.LoadBalancerRingHashConfig{},
			},
			expected: func() *envoyclusterv3.Cluster {
				msg, _ := utils.MessageToAny(&ringhashv3.RingHash{})
				return &envoyclusterv3.Cluster{
					Name: "test",
					LoadBalancingPolicy: &envoyclusterv3.LoadBalancingPolicy{
						Policies: []*envoyclusterv3.LoadBalancingPolicy_Policy{{
							TypedExtensionConfig: &envoycorev3.TypedExtensionConfig{
								Name:        "envoy.load_balancing_policies.ring_hash",
								TypedConfig: msg,
							},
						}},
					},
					CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
				}
			}(),
		},
		{
			name: "RingHash full config",
			config: &kgateway.LoadBalancer{
				RingHash: &kgateway.LoadBalancerRingHashConfig{
					MinimumRingSize: new(int64(10)),
					MaximumRingSize: new(int64(100)),
				},
			},
			expected: func() *envoyclusterv3.Cluster {
				rh := &ringhashv3.RingHash{
					MinimumRingSize: &wrapperspb.UInt64Value{Value: 10},
					MaximumRingSize: &wrapperspb.UInt64Value{Value: 100},
				}
				msg, _ := utils.MessageToAny(rh)
				return &envoyclusterv3.Cluster{
					Name: "test",
					LoadBalancingPolicy: &envoyclusterv3.LoadBalancingPolicy{
						Policies: []*envoyclusterv3.LoadBalancingPolicy_Policy{{
							TypedExtensionConfig: &envoycorev3.TypedExtensionConfig{
								Name:        "envoy.load_balancing_policies.ring_hash",
								TypedConfig: msg,
							},
						}},
					},
					CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
				}
			}(),
		},
		{
			name: "RingHash with hash policies",
			config: &kgateway.LoadBalancer{
				RingHash: &kgateway.LoadBalancerRingHashConfig{
					HashPolicies: []kgateway.HashPolicy{
						{
							Header: &kgateway.Header{
								Name: "x-user-id",
							},
						},
						{
							Cookie: &kgateway.Cookie{
								Name: "session-id",
							},
						},
					},
				},
			},
			expected: func() *envoyclusterv3.Cluster {
				msg, _ := utils.MessageToAny(&ringhashv3.RingHash{
					ConsistentHashingLbConfig: &envoycommonv3.ConsistentHashingLbConfig{
						HashPolicy: constructHashPolicy([]kgateway.HashPolicy{
							{
								Header: &kgateway.Header{
									Name: "x-user-id",
								},
							},
							{
								Cookie: &kgateway.Cookie{
									Name: "session-id",
								},
							},
						}),
					},
				})
				return &envoyclusterv3.Cluster{
					Name: "test",
					LoadBalancingPolicy: &envoyclusterv3.LoadBalancingPolicy{
						Policies: []*envoyclusterv3.LoadBalancingPolicy_Policy{{
							TypedExtensionConfig: &envoycorev3.TypedExtensionConfig{
								Name:        "envoy.load_balancing_policies.ring_hash",
								TypedConfig: msg,
							},
						}},
					},
					CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
				}
			}(),
		},
		{
			name: "Maglev with hash policies",
			config: &kgateway.LoadBalancer{
				Maglev: &kgateway.LoadBalancerMaglevConfig{
					HashPolicies: []kgateway.HashPolicy{
						{
							Header: &kgateway.Header{
								Name: "x-user-id",
							},
						},
						{
							Cookie: &kgateway.Cookie{
								Name: "session-id",
							},
						},
					},
				},
			},
			expected: func() *envoyclusterv3.Cluster {
				msg, _ := utils.MessageToAny(&maglevv3.Maglev{
					ConsistentHashingLbConfig: &envoycommonv3.ConsistentHashingLbConfig{
						HashPolicy: constructHashPolicy([]kgateway.HashPolicy{
							{
								Header: &kgateway.Header{
									Name: "x-user-id",
								},
							},
							{
								Cookie: &kgateway.Cookie{
									Name: "session-id",
								},
							},
						}),
					},
				})
				return &envoyclusterv3.Cluster{
					Name: "test",
					LoadBalancingPolicy: &envoyclusterv3.LoadBalancingPolicy{
						Policies: []*envoyclusterv3.LoadBalancingPolicy_Policy{{
							TypedExtensionConfig: &envoycorev3.TypedExtensionConfig{
								Name:        "envoy.load_balancing_policies.maglev",
								TypedConfig: msg,
							},
						}},
					},
					CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
				}
			}(),
		},
		{
			name: "Maglev",
			config: &kgateway.LoadBalancer{
				Maglev: &kgateway.LoadBalancerMaglevConfig{},
			},
			expected: func() *envoyclusterv3.Cluster {
				msg, _ := utils.MessageToAny(&maglevv3.Maglev{})
				return &envoyclusterv3.Cluster{
					Name: "test",
					LoadBalancingPolicy: &envoyclusterv3.LoadBalancingPolicy{
						Policies: []*envoyclusterv3.LoadBalancingPolicy_Policy{{
							TypedExtensionConfig: &envoycorev3.TypedExtensionConfig{
								Name:        "envoy.load_balancing_policies.maglev",
								TypedConfig: msg,
							},
						}},
					},
					CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
				}
			}(),
		},
		{
			name: "CloseConnectionsOnHostSetChange",
			config: &kgateway.LoadBalancer{
				CloseConnectionsOnHostSetChange: new(true),
			},
			expected: &envoyclusterv3.Cluster{
				Name: "test",
				CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{
					CloseConnectionsOnHostSetChange: true,
				},
			},
		},
		{
			name: "RingHash: UseHostnameForHashing, STRICT_DNS",
			config: &kgateway.LoadBalancer{
				RingHash: &kgateway.LoadBalancerRingHashConfig{
					UseHostnameForHashing: new(true),
				},
			},
			cluster: &envoyclusterv3.Cluster{
				ClusterDiscoveryType: &envoyclusterv3.Cluster_Type{
					Type: envoyclusterv3.Cluster_STRICT_DNS,
				},
			},
			expected: func() *envoyclusterv3.Cluster {
				msg, _ := utils.MessageToAny(&ringhashv3.RingHash{
					ConsistentHashingLbConfig: &envoycommonv3.ConsistentHashingLbConfig{
						UseHostnameForHashing: true,
					},
				})
				return &envoyclusterv3.Cluster{
					Name:                 "test",
					ClusterDiscoveryType: &envoyclusterv3.Cluster_Type{Type: envoyclusterv3.Cluster_STRICT_DNS},
					LoadBalancingPolicy: &envoyclusterv3.LoadBalancingPolicy{
						Policies: []*envoyclusterv3.LoadBalancingPolicy_Policy{{
							TypedExtensionConfig: &envoycorev3.TypedExtensionConfig{
								Name:        "envoy.load_balancing_policies.ring_hash",
								TypedConfig: msg,
							},
						}},
					},
					CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
				}
			}(),
		},
		{
			name: "RingHash: UseHostnameForHashing, DnsCluster",
			config: &kgateway.LoadBalancer{
				RingHash: &kgateway.LoadBalancerRingHashConfig{
					UseHostnameForHashing: new(true),
				},
			},
			cluster: func() *envoyclusterv3.Cluster {
				dnsClusterMsg, _ := utils.MessageToAny(&envoydnsv3.DnsCluster{})
				return &envoyclusterv3.Cluster{
					ClusterDiscoveryType: &envoyclusterv3.Cluster_ClusterType{
						ClusterType: &envoyclusterv3.Cluster_CustomClusterType{
							Name:        dnsClusterExtensionName,
							TypedConfig: dnsClusterMsg,
						},
					},
				}
			}(),
			expected: func() *envoyclusterv3.Cluster {
				dnsClusterMsg, _ := utils.MessageToAny(&envoydnsv3.DnsCluster{})
				msg, _ := utils.MessageToAny(&ringhashv3.RingHash{
					ConsistentHashingLbConfig: &envoycommonv3.ConsistentHashingLbConfig{
						UseHostnameForHashing: true,
					},
				})
				return &envoyclusterv3.Cluster{
					Name: "test",
					ClusterDiscoveryType: &envoyclusterv3.Cluster_ClusterType{
						ClusterType: &envoyclusterv3.Cluster_CustomClusterType{
							Name:        dnsClusterExtensionName,
							TypedConfig: dnsClusterMsg,
						},
					},
					LoadBalancingPolicy: &envoyclusterv3.LoadBalancingPolicy{
						Policies: []*envoyclusterv3.LoadBalancingPolicy_Policy{{
							TypedExtensionConfig: &envoycorev3.TypedExtensionConfig{
								Name:        "envoy.load_balancing_policies.ring_hash",
								TypedConfig: msg,
							},
						}},
					},
					CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
				}
			}(),
		},
		{
			name: "RingHash: UseHostnameForHashing, DnsCluster AllAddressesInSingleEndpoint",
			config: &kgateway.LoadBalancer{
				RingHash: &kgateway.LoadBalancerRingHashConfig{
					UseHostnameForHashing: new(true),
				},
			},
			cluster: func() *envoyclusterv3.Cluster {
				dnsClusterMsg, _ := utils.MessageToAny(&envoydnsv3.DnsCluster{
					AllAddressesInSingleEndpoint: true,
				})
				return &envoyclusterv3.Cluster{
					ClusterDiscoveryType: &envoyclusterv3.Cluster_ClusterType{
						ClusterType: &envoyclusterv3.Cluster_CustomClusterType{
							Name:        dnsClusterExtensionName,
							TypedConfig: dnsClusterMsg,
						},
					},
				}
			}(),
			expected: func() *envoyclusterv3.Cluster {
				dnsClusterMsg, _ := utils.MessageToAny(&envoydnsv3.DnsCluster{
					AllAddressesInSingleEndpoint: true,
				})
				msg, _ := utils.MessageToAny(&ringhashv3.RingHash{
					ConsistentHashingLbConfig: &envoycommonv3.ConsistentHashingLbConfig{
						UseHostnameForHashing: false,
					},
				})
				return &envoyclusterv3.Cluster{
					Name: "test",
					ClusterDiscoveryType: &envoyclusterv3.Cluster_ClusterType{
						ClusterType: &envoyclusterv3.Cluster_CustomClusterType{
							Name:        dnsClusterExtensionName,
							TypedConfig: dnsClusterMsg,
						},
					},
					LoadBalancingPolicy: &envoyclusterv3.LoadBalancingPolicy{
						Policies: []*envoyclusterv3.LoadBalancingPolicy_Policy{{
							TypedExtensionConfig: &envoycorev3.TypedExtensionConfig{
								Name:        "envoy.load_balancing_policies.ring_hash",
								TypedConfig: msg,
							},
						}},
					},
					CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
				}
			}(),
		},
		{
			name: "Ringhash: UseHostnameForHashing, EDS",
			config: &kgateway.LoadBalancer{
				RingHash: &kgateway.LoadBalancerRingHashConfig{
					UseHostnameForHashing: new(true),
				},
			},
			cluster: &envoyclusterv3.Cluster{
				ClusterDiscoveryType: &envoyclusterv3.Cluster_Type{
					Type: envoyclusterv3.Cluster_EDS,
				},
			},
			expected: func() *envoyclusterv3.Cluster {
				msg, _ := utils.MessageToAny(&ringhashv3.RingHash{
					ConsistentHashingLbConfig: &envoycommonv3.ConsistentHashingLbConfig{
						UseHostnameForHashing: false,
					},
				})
				return &envoyclusterv3.Cluster{
					Name:                 "test",
					ClusterDiscoveryType: &envoyclusterv3.Cluster_Type{Type: envoyclusterv3.Cluster_EDS},
					LoadBalancingPolicy: &envoyclusterv3.LoadBalancingPolicy{
						Policies: []*envoyclusterv3.LoadBalancingPolicy_Policy{{
							TypedExtensionConfig: &envoycorev3.TypedExtensionConfig{
								Name:        "envoy.load_balancing_policies.ring_hash",
								TypedConfig: msg,
							},
						}},
					},
					CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
				}
			}(),
		},
		{
			name: "ZoneAware: PreferLocal with defaults",
			config: &kgateway.LoadBalancer{
				RoundRobin: &kgateway.LoadBalancerRoundRobinConfig{},
				ZoneAware: &kgateway.ZoneAwareLoadBalancer{
					PreferLocal: &kgateway.ZoneAwarePreferLocal{},
				},
			},
			expected: func() *envoyclusterv3.Cluster {
				msg, _ := utils.MessageToAny(&roundrobinv3.RoundRobin{
					LocalityLbConfig: &envoycommonv3.LocalityLbConfig{
						LocalityConfigSpecifier: &envoycommonv3.LocalityLbConfig_ZoneAwareLbConfig_{
							ZoneAwareLbConfig: &envoycommonv3.LocalityLbConfig_ZoneAwareLbConfig{
								RoutingEnabled: &typev3.Percent{Value: defaultZoneAwareRoutingEnabledPercent},
								MinClusterSize: &wrapperspb.UInt64Value{Value: defaultZoneAwareMinClusterSize},
							},
						},
					},
				})
				return &envoyclusterv3.Cluster{
					Name: "test",
					LoadBalancingPolicy: &envoyclusterv3.LoadBalancingPolicy{
						Policies: []*envoyclusterv3.LoadBalancingPolicy_Policy{{
							TypedExtensionConfig: &envoycorev3.TypedExtensionConfig{
								Name:        "envoy.load_balancing_policies.round_robin",
								TypedConfig: msg,
							},
						}},
					},
					CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
				}
			}(),
		},
		{
			name: "ZoneAware: PreferLocal with custom values",
			config: &kgateway.LoadBalancer{
				LeastRequest: &kgateway.LoadBalancerLeastRequestConfig{
					ChoiceCount: 5,
				},
				ZoneAware: &kgateway.ZoneAwareLoadBalancer{
					PreferLocal: &kgateway.ZoneAwarePreferLocal{
						MinEndpointsThreshold: new(uint64(10)),
						RoutingEnabled:        new(int32(75)),
					},
				},
			},
			expected: func() *envoyclusterv3.Cluster {
				msg, _ := utils.MessageToAny(&leastrequestv3.LeastRequest{
					ChoiceCount: &wrapperspb.UInt32Value{Value: 5},
					LocalityLbConfig: &envoycommonv3.LocalityLbConfig{
						LocalityConfigSpecifier: &envoycommonv3.LocalityLbConfig_ZoneAwareLbConfig_{
							ZoneAwareLbConfig: &envoycommonv3.LocalityLbConfig_ZoneAwareLbConfig{
								RoutingEnabled: &typev3.Percent{Value: 75},
								MinClusterSize: &wrapperspb.UInt64Value{Value: 10},
							},
						},
					},
				})
				return &envoyclusterv3.Cluster{
					Name: "test",
					LoadBalancingPolicy: &envoyclusterv3.LoadBalancingPolicy{
						Policies: []*envoyclusterv3.LoadBalancingPolicy_Policy{{
							TypedExtensionConfig: &envoycorev3.TypedExtensionConfig{
								Name:        "envoy.load_balancing_policies.least_request",
								TypedConfig: msg,
							},
						}},
					},
					CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
				}
			}(),
		},
		{
			name: "ZoneAware: PreferLocal force emits native Envoy forceLocalZone",
			config: &kgateway.LoadBalancer{
				Random: &kgateway.LoadBalancerRandomConfig{},
				ZoneAware: &kgateway.ZoneAwareLoadBalancer{
					PreferLocal: &kgateway.ZoneAwarePreferLocal{
						Force: &kgateway.ZoneAwareForce{
							MinEndpointsInZoneThreshold: new(uint32(3)),
						},
					},
				},
			},
			expected: func() *envoyclusterv3.Cluster {
				msg, _ := utils.MessageToAny(&randomv3.Random{
					LocalityLbConfig: &envoycommonv3.LocalityLbConfig{
						LocalityConfigSpecifier: &envoycommonv3.LocalityLbConfig_ZoneAwareLbConfig_{
							ZoneAwareLbConfig: &envoycommonv3.LocalityLbConfig_ZoneAwareLbConfig{
								RoutingEnabled: &typev3.Percent{Value: defaultZoneAwareRoutingEnabledPercent},
								MinClusterSize: &wrapperspb.UInt64Value{Value: defaultZoneAwareMinClusterSize},
								ForceLocalZone: &envoycommonv3.LocalityLbConfig_ZoneAwareLbConfig_ForceLocalZone{
									MinSize: &wrapperspb.UInt32Value{Value: 3},
								},
							},
						},
					},
				})
				return &envoyclusterv3.Cluster{
					Name: "test",
					LoadBalancingPolicy: &envoyclusterv3.LoadBalancingPolicy{
						Policies: []*envoyclusterv3.LoadBalancingPolicy_Policy{{
							TypedExtensionConfig: &envoycorev3.TypedExtensionConfig{
								Name:        "envoy.load_balancing_policies.random",
								TypedConfig: msg,
							},
						}},
					},
					CommonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
				}
			}(),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cluster := test.cluster
			if cluster == nil {
				cluster = &envoyclusterv3.Cluster{}
			}
			cluster.Name = "test"
			expected := proto.Clone(test.expected).(*envoyclusterv3.Cluster)
			lbConfig, err := translateLoadBalancerConfig(test.config, "policy", "default")
			if err != nil {
				t.Fatalf("failed to translate load balancer config: %v", err)
			}
			applyLoadBalancerConfig(lbConfig, cluster)
			if !proto.Equal(cluster, expected) {
				t.Errorf("expected %v, got %v", expected, cluster)
			}
		})
	}
}

// localityWeightedLbConfig returns the locality-weighted LocalityLbConfig that
// translateLoadBalancerConfig attaches to typed round_robin/least_request/random
// policies by default, suppressing Envoy's implicit zone-aware routing.
func localityWeightedLbConfig() *envoycommonv3.LocalityLbConfig {
	return &envoycommonv3.LocalityLbConfig{
		LocalityConfigSpecifier: &envoycommonv3.LocalityLbConfig_LocalityWeightedLbConfig_{
			LocalityWeightedLbConfig: &envoycommonv3.LocalityLbConfig_LocalityWeightedLbConfig{},
		},
	}
}

func TestConstructHashPolicy(t *testing.T) {
	tests := []struct {
		name         string
		hashPolicies []kgateway.HashPolicy
		expected     []*envoyroutev3.RouteAction_HashPolicy
	}{
		{
			name:         "nil hash policies",
			hashPolicies: nil,
			expected:     nil,
		},
		{
			name:         "empty hash policies",
			hashPolicies: []kgateway.HashPolicy{},
			expected:     nil,
		},
		{
			name: "header hash policy",
			hashPolicies: []kgateway.HashPolicy{
				{
					Header: &kgateway.Header{
						Name: "x-user-id",
					},
					Terminal: new(true),
				},
			},
			expected: []*envoyroutev3.RouteAction_HashPolicy{
				{
					Terminal: true,
					PolicySpecifier: &envoyroutev3.RouteAction_HashPolicy_Header_{
						Header: &envoyroutev3.RouteAction_HashPolicy_Header{
							HeaderName: "x-user-id",
						},
					},
				},
			},
		},
		{
			name: "cookie hash policy without TTL and path",
			hashPolicies: []kgateway.HashPolicy{
				{
					Cookie: &kgateway.Cookie{
						Name: "session-id",
					},
				},
			},
			expected: []*envoyroutev3.RouteAction_HashPolicy{
				{
					Terminal: false,
					PolicySpecifier: &envoyroutev3.RouteAction_HashPolicy_Cookie_{
						Cookie: &envoyroutev3.RouteAction_HashPolicy_Cookie{
							Name: "session-id",
						},
					},
				},
			},
		},
		{
			name: "cookie hash policy with TTL and path",
			hashPolicies: []kgateway.HashPolicy{
				{
					Cookie: &kgateway.Cookie{
						Name: "session-id",
						TTL: &metav1.Duration{
							Duration: 30 * time.Minute,
						},
						Path: new("/api"),
					},
					Terminal: new(true),
				},
			},
			expected: []*envoyroutev3.RouteAction_HashPolicy{
				{
					Terminal: true,
					PolicySpecifier: &envoyroutev3.RouteAction_HashPolicy_Cookie_{
						Cookie: &envoyroutev3.RouteAction_HashPolicy_Cookie{
							Name: "session-id",
							Ttl:  durationpb.New(30 * time.Minute),
							Path: "/api",
						},
					},
				},
			},
		},
		{
			name: "cookie hash policy with all attributes",
			hashPolicies: []kgateway.HashPolicy{
				{
					Cookie: &kgateway.Cookie{
						Name:     "session-id",
						Secure:   new(true),
						HttpOnly: new(true),
						SameSite: new("Strict"),
					},
				},
			},
			expected: []*envoyroutev3.RouteAction_HashPolicy{
				{
					Terminal: false,
					PolicySpecifier: &envoyroutev3.RouteAction_HashPolicy_Cookie_{
						Cookie: &envoyroutev3.RouteAction_HashPolicy_Cookie{
							Name: "session-id",
							Attributes: []*envoyroutev3.RouteAction_HashPolicy_CookieAttribute{
								{Name: "Secure", Value: "true"},
								{Name: "HttpOnly", Value: "true"},
								{Name: "SameSite", Value: "Strict"},
							},
						},
					},
				},
			},
		},
		{
			name: "source IP hash policy",
			hashPolicies: []kgateway.HashPolicy{
				{
					SourceIP: &kgateway.SourceIP{},
					Terminal: new(false),
				},
			},
			expected: []*envoyroutev3.RouteAction_HashPolicy{
				{
					Terminal: false,
					PolicySpecifier: &envoyroutev3.RouteAction_HashPolicy_ConnectionProperties_{
						ConnectionProperties: &envoyroutev3.RouteAction_HashPolicy_ConnectionProperties{
							SourceIp: true,
						},
					},
				},
			},
		},
		{
			name: "multiple hash policies",
			hashPolicies: []kgateway.HashPolicy{
				{
					Header: &kgateway.Header{
						Name: "x-user-id",
					},
					Terminal: new(true),
				},
				{
					Cookie: &kgateway.Cookie{
						Name: "session-id",
						TTL: &metav1.Duration{
							Duration: 1 * time.Hour,
						},
					},
				},
				{
					SourceIP: &kgateway.SourceIP{},
				},
			},
			expected: []*envoyroutev3.RouteAction_HashPolicy{
				{
					Terminal: true,
					PolicySpecifier: &envoyroutev3.RouteAction_HashPolicy_Header_{
						Header: &envoyroutev3.RouteAction_HashPolicy_Header{
							HeaderName: "x-user-id",
						},
					},
				},
				{
					Terminal: false,
					PolicySpecifier: &envoyroutev3.RouteAction_HashPolicy_Cookie_{
						Cookie: &envoyroutev3.RouteAction_HashPolicy_Cookie{
							Name: "session-id",
							Ttl:  durationpb.New(1 * time.Hour),
						},
					},
				},
				{
					Terminal: false,
					PolicySpecifier: &envoyroutev3.RouteAction_HashPolicy_ConnectionProperties_{
						ConnectionProperties: &envoyroutev3.RouteAction_HashPolicy_ConnectionProperties{
							SourceIp: true,
						},
					},
				},
			},
		},
		{
			name: "cookie hash policy with nil TTL",
			hashPolicies: []kgateway.HashPolicy{
				{
					Cookie: &kgateway.Cookie{
						Name: "session-id",
						TTL:  nil,
						Path: new("/api"),
					},
					Terminal: new(false),
				},
			},
			expected: []*envoyroutev3.RouteAction_HashPolicy{
				{
					Terminal: false,
					PolicySpecifier: &envoyroutev3.RouteAction_HashPolicy_Cookie_{
						Cookie: &envoyroutev3.RouteAction_HashPolicy_Cookie{
							Name: "session-id",
							Path: "/api",
						},
					},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual := constructHashPolicy(tt.hashPolicies)
			assert.Equal(t, tt.expected, actual)
		})
	}
}

func TestTranslateZoneAwareForceIR(t *testing.T) {
	t.Run("prefer local force mode stores threshold in IR", func(t *testing.T) {
		config := &kgateway.LoadBalancer{
			RoundRobin: &kgateway.LoadBalancerRoundRobinConfig{},
			ZoneAware: &kgateway.ZoneAwareLoadBalancer{
				PreferLocal: &kgateway.ZoneAwarePreferLocal{
					Force: &kgateway.ZoneAwareForce{
						MinEndpointsInZoneThreshold: new(uint32(5)),
					},
				},
			},
		}
		ir, err := translateLoadBalancerConfig(config, "test-policy", "default")
		assert.NoError(t, err)
		assert.True(t, ir.hasZoneAware)
		assert.NotNil(t, ir.zoneAwareForceMinEndpoints)
		assert.Equal(t, uint32(5), *ir.zoneAwareForceMinEndpoints)
	})

	t.Run("prefer local force mode default threshold is 1", func(t *testing.T) {
		config := &kgateway.LoadBalancer{
			RoundRobin: &kgateway.LoadBalancerRoundRobinConfig{},
			ZoneAware: &kgateway.ZoneAwareLoadBalancer{
				PreferLocal: &kgateway.ZoneAwarePreferLocal{
					Force: &kgateway.ZoneAwareForce{},
				},
			},
		}
		ir, err := translateLoadBalancerConfig(config, "test-policy", "default")
		assert.NoError(t, err)
		assert.True(t, ir.hasZoneAware)
		assert.NotNil(t, ir.zoneAwareForceMinEndpoints)
		assert.Equal(t, uint32(1), *ir.zoneAwareForceMinEndpoints)
	})

	t.Run("prefer local mode does not set zoneAwareForce", func(t *testing.T) {
		config := &kgateway.LoadBalancer{
			RoundRobin: &kgateway.LoadBalancerRoundRobinConfig{},
			ZoneAware: &kgateway.ZoneAwareLoadBalancer{
				PreferLocal: &kgateway.ZoneAwarePreferLocal{},
			},
		}
		ir, err := translateLoadBalancerConfig(config, "test-policy", "default")
		assert.NoError(t, err)
		assert.True(t, ir.hasZoneAware)
		assert.Nil(t, ir.zoneAwareForceMinEndpoints)
	})
}

func TestLoadBalancerConfigIREqualsWithZoneAware(t *testing.T) {
	u32 := func(v uint32) *uint32 { return &v }

	t.Run("both with same zoneAwareForceMinEndpoints are equal", func(t *testing.T) {
		a := &LoadBalancerConfigIR{
			commonLbConfig:             &envoyclusterv3.Cluster_CommonLbConfig{},
			zoneAwareForceMinEndpoints: u32(3),
		}
		b := &LoadBalancerConfigIR{
			commonLbConfig:             &envoyclusterv3.Cluster_CommonLbConfig{},
			zoneAwareForceMinEndpoints: u32(3),
		}
		assert.True(t, a.Equals(b))
	})

	t.Run("different zoneAwareForceMinEndpoints are not equal", func(t *testing.T) {
		a := &LoadBalancerConfigIR{
			commonLbConfig:             &envoyclusterv3.Cluster_CommonLbConfig{},
			zoneAwareForceMinEndpoints: u32(3),
		}
		b := &LoadBalancerConfigIR{
			commonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
		}
		assert.False(t, a.Equals(b))
	})

	t.Run("different zoneAware presence is not equal", func(t *testing.T) {
		a := &LoadBalancerConfigIR{
			commonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
			hasZoneAware:   true,
		}
		b := &LoadBalancerConfigIR{
			commonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
		}
		assert.False(t, a.Equals(b))
	})

	t.Run("both nil zoneAwareForceMinEndpoints are equal", func(t *testing.T) {
		a := &LoadBalancerConfigIR{
			commonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
		}
		b := &LoadBalancerConfigIR{
			commonLbConfig: &envoyclusterv3.Cluster_CommonLbConfig{},
		}
		assert.True(t, a.Equals(b))
	})

	t.Run("different zoneAwareForceMinEndpoints values are not equal", func(t *testing.T) {
		a := &LoadBalancerConfigIR{
			commonLbConfig:             &envoyclusterv3.Cluster_CommonLbConfig{},
			zoneAwareForceMinEndpoints: u32(3),
		}
		b := &LoadBalancerConfigIR{
			commonLbConfig:             &envoyclusterv3.Cluster_CommonLbConfig{},
			zoneAwareForceMinEndpoints: u32(7),
		}
		assert.False(t, a.Equals(b))
	})
}

// TestLoadBalancerHashBalanceFactor parses a BackendConfigPolicy loadBalancer
// fragment exactly as the API server would and verifies that hashBalanceFactor
// reaches the typed Envoy consistent-hashing config. Parsing from YAML (rather
// than building the Go struct directly) keeps this a black-box check that the
// field is actually exposed on the CRD, not just wired into translation.
func TestLoadBalancerHashBalanceFactor(t *testing.T) {
	tests := []struct {
		name      string
		config    string
		extension string
		factor    uint32
	}{
		{
			name: "ringHash",
			config: `
loadBalancer:
  ringHash:
    hashBalanceFactor: 150
`,
			extension: "envoy.load_balancing_policies.ring_hash",
			factor:    150,
		},
		{
			name: "ringHash alongside hash policies",
			config: `
loadBalancer:
  ringHash:
    hashBalanceFactor: 200
    hashPolicies:
    - header:
        name: x-user-id
`,
			extension: "envoy.load_balancing_policies.ring_hash",
			factor:    200,
		},
		{
			name: "maglev",
			config: `
loadBalancer:
  maglev:
    hashBalanceFactor: 125
`,
			extension: "envoy.load_balancing_policies.maglev",
			factor:    125,
		},
		{
			name: "maglev alongside hash policies",
			config: `
loadBalancer:
  maglev:
    hashBalanceFactor: 175
    hashPolicies:
    - cookie:
        name: session-id
`,
			extension: "envoy.load_balancing_policies.maglev",
			factor:    175,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var fragment struct {
				LoadBalancer *kgateway.LoadBalancer `json:"loadBalancer,omitempty"`
			}
			require.NoError(t, yaml.Unmarshal([]byte(test.config), &fragment))
			require.NotNil(t, fragment.LoadBalancer)

			ir, err := translateLoadBalancerConfig(fragment.LoadBalancer, "policy", "default")
			require.NoError(t, err)

			cluster := &envoyclusterv3.Cluster{Name: "test"}
			applyLoadBalancerConfig(ir, cluster)

			policies := cluster.GetLoadBalancingPolicy().GetPolicies()
			require.Len(t, policies, 1)
			typedCfg := policies[0].GetTypedExtensionConfig()
			require.Equal(t, test.extension, typedCfg.GetName())

			msg, err := utils.AnyToMessage(typedCfg.GetTypedConfig())
			require.NoError(t, err)

			var got *wrapperspb.UInt32Value
			switch m := msg.(type) {
			case *ringhashv3.RingHash:
				got = m.GetConsistentHashingLbConfig().GetHashBalanceFactor()
			case *maglevv3.Maglev:
				got = m.GetConsistentHashingLbConfig().GetHashBalanceFactor()
			default:
				t.Fatalf("unexpected load balancing policy type %T", msg)
			}
			require.NotNil(t, got, "hashBalanceFactor was not translated to Envoy's consistent hashing config")
			assert.Equal(t, test.factor, got.GetValue())
		})
	}
}
