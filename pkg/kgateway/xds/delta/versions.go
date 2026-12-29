package delta

import (
	"strconv"
	"sync"

	"github.com/cespare/xxhash/v2"
	envoycache "github.com/envoyproxy/go-control-plane/pkg/cache/v3"
	"google.golang.org/protobuf/proto"
)

// versionIndex holds per-resource versions for each published node, shared by
// the node's connections. A version is the xxhash of the resource's
// deterministic encoding, so it is stable across controller restarts and
// replicas: a reconnecting proxy's initial_resource_versions match whatever
// still has the same content.
//
// An entry is reused while the snapshot holds the same proto pointer under the
// same name. Published resources are immutable, as for go-control-plane's own
// caches, so pointer equality means equal content. A rebuilt but equal
// resource costs one encoding to find that out.
type versionIndex struct {
	mu    sync.Mutex
	nodes map[string]map[string]map[string]versionEntry // node -> type -> name
}

type versionEntry struct {
	msg     proto.Message
	version string
}

func newVersionIndex() *versionIndex {
	return &versionIndex{nodes: make(map[string]map[string]map[string]versionEntry)}
}

// marshal is the encoding used both for versions and for responses.
func marshal(msg proto.Message) ([]byte, error) {
	return proto.MarshalOptions{Deterministic: true}.Marshal(msg)
}

func hashVersion(b []byte) string {
	return strconv.FormatUint(xxhash.Sum64(b), 16)
}

// ResourceVersion is the version delta streams give msg: a hash of its
// deterministic encoding, what a proxy holding msg reports on reconnect.
func ResourceVersion(msg proto.Message) (string, error) {
	b, err := marshal(msg)
	if err != nil {
		return "", err
	}
	return hashVersion(b), nil
}

// version returns msg's version under node, typeURL and name, and its encoding
// when it had to encode msg to find the version (nil when it was known).
func (x *versionIndex) version(node, typeURL, name string, msg proto.Message) (string, []byte, error) {
	x.mu.Lock()
	byName := x.byName(node, typeURL)
	if e, ok := byName[name]; ok && e.msg == msg {
		x.mu.Unlock()
		return e.version, nil, nil
	}
	x.mu.Unlock()

	// Encode outside the lock: connections of other nodes need not wait.
	b, err := marshal(msg)
	if err != nil {
		return "", nil, err
	}
	v := hashVersion(b)

	x.mu.Lock()
	x.byName(node, typeURL)[name] = versionEntry{msg: msg, version: v}
	x.mu.Unlock()
	return v, b, nil
}

func (x *versionIndex) byName(node, typeURL string) map[string]versionEntry {
	byType := x.nodes[node]
	if byType == nil {
		byType = make(map[string]map[string]versionEntry)
		x.nodes[node] = byType
	}
	byName := byType[typeURL]
	if byName == nil {
		byName = make(map[string]versionEntry)
		byType[typeURL] = byName
	}
	return byName
}

// prune drops entries for names the node's new snapshot no longer has, so the
// index stays the size of the published snapshot.
func (x *versionIndex) prune(node string, snap envoycache.ResourceSnapshot) {
	x.mu.Lock()
	defer x.mu.Unlock()
	byType := x.nodes[node]
	for typeURL, byName := range byType {
		items := snap.GetResourcesAndTTL(typeURL)
		for name := range byName {
			if _, ok := items[name]; !ok {
				delete(byName, name)
			}
		}
	}
}

// forget drops a node whose snapshot was cleared.
func (x *versionIndex) forget(node string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	delete(x.nodes, node)
}
