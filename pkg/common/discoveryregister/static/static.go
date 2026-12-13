// Copyright © 2024 OpenIM. All rights reserved.
//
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

// Package static provides a static (configuration based) service discovery
// implementation. It reuses the existing "direct" gRPC resolver and does not
// require any external registry such as etcd, Consul or Nacos.
//
// Service addresses are provided by configuration (or the
// AIM_DISCOVERY_STATIC_SERVICES environment variable) in the form of
// "serviceName: [host:port, ...]".
package static

import (
	"context"
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/aim-im/aim-tools/discovery"
	"github.com/aim-im/aim-tools/errs"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	_ "github.com/aim-im/aim-server/v3/pkg/common/discoveryregister/direct"
)

// EnvStaticServices optionally overrides the static service addresses from
// configuration. Format: "user=127.0.0.1:61015,127.0.0.1:61016;group=127.0.0.1:61034".
const EnvStaticServices = "AIM_DISCOVERY_STATIC_SERVICES"

// Registry is a SvcDiscoveryRegistry backed by static configuration.
// Registration is a no-op (the configured address list is authoritative),
// key/value operations are unsupported, and connections are dialed through
// the "direct" resolver which load-balances across all configured addresses.
type Registry struct {
	mu       sync.RWMutex
	services map[string][]string
	opts     []grpc.DialOption
	conns    map[string]*grpc.ClientConn

	selfService string
	selfTarget  string
}

// New builds a static registry. All required service names must be configured,
// otherwise creation fails and lists every missing service.
func New(services map[string][]string, required []string) (*Registry, error) {
	merged, err := mergedServices(services)
	if err != nil {
		return nil, err
	}
	if len(merged) == 0 {
		return nil, errs.New("static discovery config is empty: no service address configured").Wrap()
	}

	var missing []string
	for _, name := range required {
		if name == "" {
			continue
		}
		if len(merged[strings.ToLower(name)]) == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, errs.New("static discovery config missing service addresses",
			"missing", strings.Join(missing, ","), "configFile", "discovery.yml", "env", EnvStaticServices).Wrap()
	}

	for name, addrs := range merged {
		if len(addrs) == 0 {
			return nil, errs.New("static discovery service has empty address list", "service", name).Wrap()
		}
		for _, addr := range addrs {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, errs.New("static discovery address is not host:port", "service", name, "address", addr).Wrap()
			}
			if host == "" {
				return nil, errs.New("static discovery address has empty host", "service", name, "address", addr).Wrap()
			}
			if p, err := strconv.Atoi(port); err != nil || p <= 0 || p > 65535 {
				return nil, errs.New("static discovery address has invalid port", "service", name, "address", addr).Wrap()
			}
		}
	}

	return &Registry{
		services: merged,
		conns:    make(map[string]*grpc.ClientConn),
		opts: []grpc.DialOption{
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		},
	}, nil
}

func mergedServices(services map[string][]string) (map[string][]string, error) {
	merged := make(map[string][]string, len(services))
	for name, addrs := range services {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		for _, addr := range addrs {
			addr = strings.TrimSpace(addr)
			if addr == "" {
				continue
			}
			merged[strings.ToLower(name)] = append(merged[strings.ToLower(name)], addr)
		}
	}

	raw := strings.TrimSpace(os.Getenv(EnvStaticServices))
	if raw == "" {
		return merged, nil
	}
	for _, item := range strings.Split(raw, ";") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		kv := strings.SplitN(item, "=", 2)
		if len(kv) != 2 {
			return nil, errs.New("invalid static discovery env", "env", EnvStaticServices, "item", item).Wrap()
		}
		name := strings.TrimSpace(kv[0])
		var addrs []string
		for _, addr := range strings.Split(kv[1], ",") {
			if addr = strings.TrimSpace(addr); addr != "" {
				addrs = append(addrs, addr)
			}
		}
		if name == "" || len(addrs) == 0 {
			return nil, errs.New("invalid static discovery env", "env", EnvStaticServices, "item", item).Wrap()
		}
		merged[strings.ToLower(name)] = addrs
	}
	return merged, nil
}

func (r *Registry) addresses(serviceName string) ([]string, error) {
	if serviceName == "" {
		return nil, errs.New("static discovery service name is empty").Wrap()
	}
	r.mu.RLock()
	addrs := r.services[strings.ToLower(serviceName)]
	r.mu.RUnlock()
	if len(addrs) == 0 {
		return nil, errs.New("static discovery service not configured", "service", serviceName).Wrap()
	}
	return addrs, nil
}

func (r *Registry) dialOption(extra ...grpc.DialOption) []grpc.DialOption {
	r.mu.RLock()
	opts := append([]grpc.DialOption{}, r.opts...)
	r.mu.RUnlock()
	return append(opts, extra...)
}

// GetConn returns a single client connection covering all configured addresses
// of the service, so the round_robin balancer can pick any healthy node.
func (r *Registry) GetConn(ctx context.Context, serviceName string, opts ...grpc.DialOption) (grpc.ClientConnInterface, error) {
	addrs, err := r.addresses(serviceName)
	if err != nil {
		return nil, err
	}
	key := serviceName
	dialOpts := r.dialOption(opts...)
	r.mu.Lock()
	defer r.mu.Unlock()
	if conn, ok := r.conns[key]; ok {
		return conn, nil
	}
	conn, err := grpc.DialContext(ctx, "direct:///"+strings.Join(addrs, ","), dialOpts...)
	if err != nil {
		return nil, errs.WrapMsg(err, "static discovery dial failed", "service", serviceName, "target", strings.Join(addrs, ","))
	}
	r.conns[key] = conn
	return conn, nil
}

// GetConns returns one client connection per configured address, matching the
// behavior of the etcd implementation (used for per-node fan-out).
func (r *Registry) GetConns(ctx context.Context, serviceName string, opts ...grpc.DialOption) ([]grpc.ClientConnInterface, error) {
	addrs, err := r.addresses(serviceName)
	if err != nil {
		return nil, err
	}
	conns := make([]grpc.ClientConnInterface, 0, len(addrs))
	dialOpts := r.dialOption(opts...)
	for _, addr := range addrs {
		key := serviceName + "|" + addr
		r.mu.Lock()
		conn, ok := r.conns[key]
		if !ok {
			var err error
			conn, err = grpc.DialContext(ctx, "direct:///"+addr, dialOpts...)
			if err != nil {
				r.mu.Unlock()
				return nil, errs.WrapMsg(err, "static discovery dial failed", "service", serviceName, "address", addr)
			}
			r.conns[key] = conn
		}
		r.mu.Unlock()
		conns = append(conns, conn)
	}
	return conns, nil
}

// IsSelfNode reports whether the given connection points at the configured
// address of the service registered by the current process.
func (r *Registry) IsSelfNode(cc grpc.ClientConnInterface) bool {
	conn, ok := cc.(*grpc.ClientConn)
	if !ok {
		return false
	}
	r.mu.RLock()
	selfTarget := r.selfTarget
	r.mu.RUnlock()
	if selfTarget == "" {
		return false
	}
	for _, addr := range endpoints(conn.Target()) {
		if addr == selfTarget {
			return true
		}
	}
	return false
}

func endpoints(target string) []string {
	if i := strings.Index(target, ":///"); i >= 0 {
		target = target[i+4:]
	}
	var ret []string
	for _, addr := range strings.Split(target, ",") {
		if addr = strings.TrimSpace(addr); addr != "" {
			ret = append(ret, addr)
		}
	}
	return ret
}

func (r *Registry) AddOption(opts ...grpc.DialOption) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, conn := range r.conns {
		_ = conn.Close()
	}
	r.conns = make(map[string]*grpc.ClientConn)
	r.opts = append(r.opts, opts...)
}

// Register validates that the listening address of the current process exists
// in the static configuration and records it for IsSelfNode.
func (r *Registry) Register(ctx context.Context, serviceName, host string, port int, opts ...grpc.DialOption) error {
	addrs, err := r.addresses(serviceName)
	if err != nil {
		return err
	}
	portStr := strconv.Itoa(port)
	for _, addr := range addrs {
		_, cfgPort, err := net.SplitHostPort(addr)
		if err != nil {
			continue
		}
		if cfgPort == portStr {
			r.mu.Lock()
			r.selfService = serviceName
			r.selfTarget = addr
			r.mu.Unlock()
			return nil
		}
	}
	return errs.New("static discovery: listening address not found in static config",
		"service", serviceName,
		"address", net.JoinHostPort(host, portStr),
		"configured", strings.Join(addrs, ",")).Wrap()
}

// Close closes all cached connections.
func (r *Registry) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, conn := range r.conns {
		_ = conn.Close()
	}
	r.conns = make(map[string]*grpc.ClientConn)
}

// GetUserIdHashGatewayHost keeps the same behavior as the etcd implementation.
func (r *Registry) GetUserIdHashGatewayHost(ctx context.Context, userId string) (string, error) {
	return "", nil
}

func notSupported(op string) error {
	return errs.WrapMsg(fmt.Errorf("%w: static discovery does not support %s", discovery.ErrNotSupported, op), op)
}

func (r *Registry) SetKey(ctx context.Context, key string, value []byte) error {
	return notSupported("SetKey")
}

func (r *Registry) SetWithLease(ctx context.Context, key string, val []byte, ttl int64) error {
	return notSupported("SetWithLease")
}

func (r *Registry) GetKey(ctx context.Context, key string) ([]byte, error) {
	return nil, notSupported("GetKey")
}

func (r *Registry) GetKeyWithPrefix(ctx context.Context, key string) ([][]byte, error) {
	return nil, notSupported("GetKeyWithPrefix")
}

func (r *Registry) WatchKey(ctx context.Context, key string, fn discovery.WatchKeyHandler) error {
	return notSupported("WatchKey")
}
