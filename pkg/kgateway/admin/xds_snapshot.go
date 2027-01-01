package admin

import (
	"fmt"
	"maps"
	"net/http"

	envoyclusterv3 "github.com/envoyproxy/go-control-plane/envoy/config/cluster/v3"
	envoycorev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	envoylistenerv3 "github.com/envoyproxy/go-control-plane/envoy/config/listener/v3"
	envoyroutev3 "github.com/envoyproxy/go-control-plane/envoy/config/route/v3"
	envoyapikeyauthv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/api_key_auth/v3"
	envoy_request_signing_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/aws_request_signing/v3"
	envoy_basic_auth_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/http/basic_auth/v3"
	envoy_hcm "github.com/envoyproxy/go-control-plane/envoy/extensions/filters/network/http_connection_manager/v3"
	envoytlsv3 "github.com/envoyproxy/go-control-plane/envoy/extensions/transport_sockets/tls/v3"
	envoy_upstreams_v3 "github.com/envoyproxy/go-control-plane/envoy/extensions/upstreams/http/v3"
	"github.com/envoyproxy/go-control-plane/pkg/cache/types"
	"github.com/envoyproxy/go-control-plane/pkg/cache/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/kgateway-dev/kgateway/v2/pkg/kgateway/utils"
)

// The xDS Snapshot is intended to return the full in-memory xDS cache that the Control Plane manages
// and serves up to running proxies.
func addXdsSnapshotHandler(path string, mux *http.ServeMux, profiles map[string]dynamicProfileDescription, cache cache.SnapshotCache) {
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		if cache == nil {
			writeJSON(w, map[string]string{"error": "Envoy xDS cache not available (Envoy controller may be disabled)"}, r)
			return
		}
		response := getXdsSnapshotDataFromCache(cache)
		writeJSON(w, response, r)
	})
	profiles[path] = func() string { return "XDS Snapshot (Envoy only)" }
}

func getXdsSnapshotDataFromCache(xdsCache cache.SnapshotCache) SnapshotResponseData {
	cacheKeys := xdsCache.GetStatusKeys()
	cacheEntries := make(map[string]any, len(cacheKeys))

	for _, k := range cacheKeys {
		xdsSnapshot, err := getXdsSnapshot(xdsCache, k)
		if err != nil {
			cacheEntries[k] = err.Error()
		} else {
			cacheEntries[k] = xdsSnapshot
		}
	}

	return completeSnapshotResponse(cacheEntries)
}

func getXdsSnapshot(xdsCache cache.SnapshotCache, k string) (c cache.ResourceSnapshot, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic occurred while getting xds snapshot: %v", r)
		}
	}()
	snap, err := xdsCache.GetSnapshot(k)
	tmp, ok := snap.(*cache.Snapshot)
	if !ok {
		return nil, fmt.Errorf("invalid snapshot type; expected *cache.Snapshot, got %T", snap)
	}
	redacted := redactSecrets(tmp)
	return redacted, err
}

func redactSecrets(snap *cache.Snapshot) *cache.Snapshot {
	if snap == nil {
		return snap
	}
	resources := snap.Resources // Resources is an array, so this makes a copy
	changed := false

	if secrets := resources[types.Secret]; len(secrets.Items) > 0 {
		items := maps.Clone(secrets.Items)
		for key, res := range items {
			original, ok := res.Resource.(*envoytlsv3.Secret)
			if !ok {
				// should never happen
				continue
			}
			redacted := &envoytlsv3.Secret{
				Name: original.Name,
				// redact actual secret data
			}
			items[key] = types.ResourceWithTTL{
				Resource: redacted,
				TTL:      res.TTL,
			}
			changed = true
		}
		secrets.Items = items
		resources[types.Secret] = secrets
	}

	for _, rType := range []types.ResponseType{
		types.Cluster,
		types.Listener,
		types.Route,
		types.ScopedRoute,
		types.VirtualHost,
	} {
		resGroup := resources[rType]
		if len(resGroup.Items) == 0 {
			continue
		}
		var clonedItems map[string]types.ResourceWithTTL
		for key, res := range resGroup.Items {
			redactedRes, ok := redactResourceCredentials(res.Resource)
			if !ok {
				continue
			}
			if clonedItems == nil {
				clonedItems = maps.Clone(resGroup.Items)
			}
			clonedItems[key] = types.ResourceWithTTL{
				Resource: redactedRes,
				TTL:      res.TTL,
			}
			changed = true
		}
		if clonedItems != nil {
			resGroup.Items = clonedItems
			resources[rType] = resGroup
		}
	}

	if !changed {
		return snap
	}

	return &cache.Snapshot{
		VersionMap: snap.VersionMap,
		Resources:  resources,
	}
}

func redactResourceCredentials(res types.Resource) (types.Resource, bool) {
	switch r := res.(type) {
	case *envoyclusterv3.Cluster:
		cloned, ok := proto.Clone(r).(*envoyclusterv3.Cluster)
		if !ok || !redactCluster(cloned) {
			return nil, false
		}
		return cloned, true
	case *envoylistenerv3.Listener:
		cloned, ok := proto.Clone(r).(*envoylistenerv3.Listener)
		if !ok || !redactListener(cloned) {
			return nil, false
		}
		return cloned, true
	case *envoyroutev3.RouteConfiguration:
		cloned, ok := proto.Clone(r).(*envoyroutev3.RouteConfiguration)
		if !ok || !redactRouteConfiguration(cloned) {
			return nil, false
		}
		return cloned, true
	case *envoyroutev3.ScopedRouteConfiguration:
		cloned, ok := proto.Clone(r).(*envoyroutev3.ScopedRouteConfiguration)
		if !ok || !redactRouteConfiguration(cloned.GetRouteConfiguration()) {
			return nil, false
		}
		return cloned, true
	case *envoyroutev3.VirtualHost:
		cloned, ok := proto.Clone(r).(*envoyroutev3.VirtualHost)
		if !ok || !redactVirtualHost(cloned) {
			return nil, false
		}
		return cloned, true
	default:
		return nil, false
	}
}

func redactCluster(c *envoyclusterv3.Cluster) bool {
	if c == nil {
		return false
	}
	changed := false
	for k, a := range c.GetTypedExtensionProtocolOptions() {
		if a == nil {
			continue
		}
		var opts envoy_upstreams_v3.HttpProtocolOptions
		if a.MessageIs(&opts) && a.UnmarshalTo(&opts) == nil {
			if redactHTTPFilters(opts.GetHttpFilters()) {
				if updated, err := utils.MessageToAny(&opts); err == nil {
					c.TypedExtensionProtocolOptions[k] = updated
					changed = true
				}
			}
			continue
		}
		if updated, ok := redactCredentialAny(a); ok {
			c.TypedExtensionProtocolOptions[k] = updated
			changed = true
		}
	}
	return changed
}

func redactListener(l *envoylistenerv3.Listener) bool {
	if l == nil {
		return false
	}
	changed := false
	if redactFilterChain(l.GetDefaultFilterChain()) {
		changed = true
	}
	for _, fc := range l.GetFilterChains() {
		if redactFilterChain(fc) {
			changed = true
		}
	}
	return changed
}

func redactFilterChain(fc *envoylistenerv3.FilterChain) bool {
	if fc == nil {
		return false
	}
	changed := false
	for _, f := range fc.GetFilters() {
		tc := f.GetTypedConfig()
		if tc == nil {
			continue
		}
		var hcm envoy_hcm.HttpConnectionManager
		if tc.MessageIs(&hcm) && tc.UnmarshalTo(&hcm) == nil {
			hcmChanged := redactHTTPFilters(hcm.GetHttpFilters())
			if rc := hcm.GetRouteConfig(); redactRouteConfiguration(rc) {
				hcmChanged = true
			}
			if hcmChanged {
				if updated, err := utils.MessageToAny(&hcm); err == nil {
					f.ConfigType = &envoylistenerv3.Filter_TypedConfig{TypedConfig: updated}
					changed = true
				}
			}
			continue
		}
		if updated, ok := redactCredentialAny(tc); ok {
			f.ConfigType = &envoylistenerv3.Filter_TypedConfig{TypedConfig: updated}
			changed = true
		}
	}
	return changed
}

func redactHTTPFilters(filters []*envoy_hcm.HttpFilter) bool {
	changed := false
	for _, f := range filters {
		tc := f.GetTypedConfig()
		if tc == nil {
			continue
		}
		if updated, ok := redactCredentialAny(tc); ok {
			f.ConfigType = &envoy_hcm.HttpFilter_TypedConfig{TypedConfig: updated}
			changed = true
		}
	}
	return changed
}

func redactRouteConfiguration(rc *envoyroutev3.RouteConfiguration) bool {
	if rc == nil {
		return false
	}
	changed := redactTypedConfigMap(rc.GetTypedPerFilterConfig())
	for _, vh := range rc.GetVirtualHosts() {
		if redactVirtualHost(vh) {
			changed = true
		}
	}
	return changed
}

func redactVirtualHost(vh *envoyroutev3.VirtualHost) bool {
	if vh == nil {
		return false
	}
	changed := redactTypedConfigMap(vh.GetTypedPerFilterConfig())
	for _, r := range vh.GetRoutes() {
		if redactTypedConfigMap(r.GetTypedPerFilterConfig()) {
			changed = true
		}
		if ra := r.GetRoute(); ra != nil {
			for _, wc := range ra.GetWeightedClusters().GetClusters() {
				if redactTypedConfigMap(wc.GetTypedPerFilterConfig()) {
					changed = true
				}
			}
		}
	}
	return changed
}

func redactTypedConfigMap(m map[string]*anypb.Any) bool {
	if len(m) == 0 {
		return false
	}
	changed := false
	for k, a := range m {
		if updated, ok := redactCredentialAny(a); ok {
			m[k] = updated
			changed = true
		}
	}
	return changed
}

func redactCredentialAny(a *anypb.Any) (*anypb.Any, bool) {
	if a == nil {
		return nil, false
	}

	var filterCfg envoyroutev3.FilterConfig
	if a.MessageIs(&filterCfg) && a.UnmarshalTo(&filterCfg) == nil {
		if updatedInner, ok := redactCredentialAny(filterCfg.GetConfig()); ok {
			filterCfg.Config = updatedInner
			if updated, err := utils.MessageToAny(&filterCfg); err == nil {
				return updated, true
			}
		}
		return nil, false
	}

	var awsSigning envoy_request_signing_v3.AwsRequestSigning
	if a.MessageIs(&awsSigning) && a.UnmarshalTo(&awsSigning) == nil {
		if ic := awsSigning.GetCredentialProvider().GetInlineCredential(); ic != nil {
			ic.AccessKeyId = ""
			ic.SecretAccessKey = ""
			ic.SessionToken = ""
			if updated, err := utils.MessageToAny(&awsSigning); err == nil {
				return updated, true
			}
		}
		return nil, false
	}

	var apiKeyPerRoute envoyapikeyauthv3.ApiKeyAuthPerRoute
	if a.MessageIs(&apiKeyPerRoute) && a.UnmarshalTo(&apiKeyPerRoute) == nil {
		if redactAPIKeyCredentials(apiKeyPerRoute.GetCredentials()) {
			if updated, err := utils.MessageToAny(&apiKeyPerRoute); err == nil {
				return updated, true
			}
		}
		return nil, false
	}

	var apiKeyGlobal envoyapikeyauthv3.ApiKeyAuth
	if a.MessageIs(&apiKeyGlobal) && a.UnmarshalTo(&apiKeyGlobal) == nil {
		if redactAPIKeyCredentials(apiKeyGlobal.GetCredentials()) {
			if updated, err := utils.MessageToAny(&apiKeyGlobal); err == nil {
				return updated, true
			}
		}
		return nil, false
	}

	var basicPerRoute envoy_basic_auth_v3.BasicAuthPerRoute
	if a.MessageIs(&basicPerRoute) && a.UnmarshalTo(&basicPerRoute) == nil {
		if redactDataSource(basicPerRoute.GetUsers()) {
			if updated, err := utils.MessageToAny(&basicPerRoute); err == nil {
				return updated, true
			}
		}
		return nil, false
	}

	var basicGlobal envoy_basic_auth_v3.BasicAuth
	if a.MessageIs(&basicGlobal) && a.UnmarshalTo(&basicGlobal) == nil {
		if redactDataSource(basicGlobal.GetUsers()) {
			if updated, err := utils.MessageToAny(&basicGlobal); err == nil {
				return updated, true
			}
		}
		return nil, false
	}

	return nil, false
}

func redactAPIKeyCredentials(creds []*envoyapikeyauthv3.Credential) bool {
	changed := false
	for _, c := range creds {
		if c != nil && c.GetKey() != "" {
			c.Key = ""
			changed = true
		}
	}
	return changed
}

func redactDataSource(ds *envoycorev3.DataSource) bool {
	if ds == nil {
		return false
	}
	switch ds.GetSpecifier().(type) {
	case *envoycorev3.DataSource_InlineBytes:
		ds.Specifier = &envoycorev3.DataSource_InlineBytes{InlineBytes: nil}
		return true
	case *envoycorev3.DataSource_InlineString:
		ds.Specifier = &envoycorev3.DataSource_InlineString{InlineString: ""}
		return true
	default:
		return false
	}
}
