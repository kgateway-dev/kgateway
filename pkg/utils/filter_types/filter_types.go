// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

//go:generate sh -c "echo '// Licensed under the Apache License, Version 2.0 (the \"License\");' > filter_types.gen.go"
//go:generate sh -c "echo '// you may not use this file except in compliance with the License.' >> filter_types.gen.go"
//go:generate sh -c "echo '// You may obtain a copy of the License at' >> filter_types.gen.go"
//go:generate sh -c "echo '//' >> filter_types.gen.go"
//go:generate sh -c "echo '//     http://www.apache.org/licenses/LICENSE-2.0' >> filter_types.gen.go"
//go:generate sh -c "echo '//' >> filter_types.gen.go"
//go:generate sh -c "echo '// Unless required by applicable law or agreed to in writing, software' >> filter_types.gen.go"
//go:generate sh -c "echo '// distributed under the License is distributed on an \"AS IS\" BASIS,' >> filter_types.gen.go"
//go:generate sh -c "echo '// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.' >> filter_types.gen.go"
//go:generate sh -c "echo '// See the License for the specific language governing permissions and' >> filter_types.gen.go"
//go:generate sh -c "echo '// limitations under the License.\n' >> filter_types.gen.go"
//go:generate sh -c "echo '// GENERATED FILE -- DO NOT EDIT\n' >> filter_types.gen.go"
//go:generate sh -c "echo 'package filter_types\n\nimport (' >> filter_types.gen.go"
//go:generate sh -c "echo '\n\t// github.com/envoyproxy/go-control-plane/envoy/...' >> filter_types.gen.go"
//go:generate sh -c "go list github.com/envoyproxy/go-control-plane/envoy/... | grep 'v[3-9]' | xargs -n1 -I{} echo '\t_ \"{}\"' >> filter_types.gen.go"
//go:generate sh -c "echo '\n\t// github.com/envoyproxy/go-control-plane/contrib/...' >> filter_types.gen.go"
// Exclude the contrib ALPN proto because it duplicates Istio's legacy ALPN package namespace
// and panics during test binary init when both are linked.
//go:generate sh -c "go list github.com/envoyproxy/go-control-plane/contrib/... | grep 'v[3-9]' | grep -v 'github.com/envoyproxy/go-control-plane/contrib/envoy/extensions/filters/http/alpn/v3' | xargs -n1 -I{} echo '\t_ \"{}\"' >> filter_types.gen.go"
//go:generate sh -c "echo '\n\t// github.com/envoyproxy/go-control-plane/ratelimit/...' >> filter_types.gen.go"
//go:generate sh -c "go list github.com/envoyproxy/go-control-plane/ratelimit/... | grep 'v[3-9]' | xargs -n1 -I{} echo '\t_ \"{}\"' >> filter_types.gen.go"
// The TypedStruct wrappers, which Envoy accepts in any typed_config, live in cncf/xds,
// not envoyproxy/go-control-plane.
//go:generate sh -c "echo '\n\t// github.com/cncf/xds/go TypedStruct wrappers' >> filter_types.gen.go"
//go:generate sh -c "go list github.com/cncf/xds/go/udpa/type/v1 github.com/cncf/xds/go/xds/type/v3 | xargs -n1 -I{} echo '\t_ \"{}\"' >> filter_types.gen.go"
//go:generate sh -c "echo ')' >> filter_types.gen.go"

package filter_types

// This package imports all Envoy filter types and the cncf/xds TypedStruct wrappers.
// The imports register the types, so a "typed_config" that uses them can be decoded.
// The imports are generated from the packages in envoyproxy/go-control-plane and
// cncf/xds. Regenerate them after updating envoyproxy/go-control-plane, in case it adds
// packages.
