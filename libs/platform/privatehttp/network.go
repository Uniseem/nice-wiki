// Package privatehttp 承载同一进程内的模块 HTTP 连接。
package privatehttp

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const suffix = ".nice-wiki.invalid"

// Address 是模块在进程内的监听标识。
func Address(module string) string { return module + suffix + ":80" }

var active atomic.Pointer[Network]

// Network 管理私有监听器和复用连接。模块入口继续使用标准 HTTP 服务端。
type Network struct {
	listeners map[string]*listener
	client    *http.Transport
}

func Install(modules []string) *Network {
	n := &Network{listeners: make(map[string]*listener, len(modules))}
	for _, module := range modules {
		addr := Address(module)
		n.listeners[addr] = &listener{addr: address(addr), incoming: make(chan net.Conn), done: make(chan struct{}), ready: make(chan struct{})}
	}
	n.client = &http.Transport{DialContext: n.dial, MaxIdleConns: 128, MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second}
	active.Store(n)
	return n
}

func (n *Network) Close() {
	active.CompareAndSwap(n, nil)
	for _, endpoint := range n.listeners {
		_ = endpoint.Close()
	}
	n.client.CloseIdleConnections()
}

func (n *Network) Ready(module string) <-chan struct{} {
	return n.listeners[Address(module)].ready
}

// AwaitReady 等待单文件部署中刚初始化的私有服务开始监听。
func AwaitReady(ctx context.Context, module string) error {
	endpoint := privateListener(Address(module))
	if endpoint == nil {
		return nil
	}
	select {
	case <-endpoint.ready:
		return nil
	case <-endpoint.done:
		return net.ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ListenAndServe 让装配器选中的模块使用内存连接，公开入口继续使用真实监听地址。
func ListenAndServe(server *http.Server) error {
	if endpoint := privateListener(server.Addr); endpoint != nil {
		return server.Serve(endpoint)
	}
	return server.ListenAndServe()
}

// Listen 供需要设置 HTTP BaseContext 的模块使用。
func Listen(ctx context.Context, addr string) (net.Listener, error) {
	if endpoint := privateListener(addr); endpoint != nil {
		return endpoint, nil
	}
	return (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
}

func privateListener(addr string) *listener {
	if n := active.Load(); n != nil {
		return n.listeners[addr]
	}
	return nil
}

// RoundTrip 按已签名的受众选择进程内模块。逻辑地址只在模块传输中使用。
func RoundTrip(request *http.Request, audience string, external http.RoundTripper) (*http.Response, error) {
	if !strings.HasSuffix(request.URL.Hostname(), suffix) {
		return external.RoundTrip(request)
	}
	n := active.Load()
	if n == nil || request.URL.Scheme != "http" || request.URL.Host != Address(audience) {
		return nil, &net.OpError{Op: "dial", Net: "in-process", Err: net.ErrClosed}
	}
	return n.client.RoundTrip(request)
}

func (n *Network) dial(ctx context.Context, _, addr string) (net.Conn, error) {
	endpoint := n.listeners[addr]
	if endpoint == nil {
		return nil, net.ErrClosed
	}
	select {
	case <-endpoint.ready:
	default:
		return nil, net.ErrClosed
	}
	client, server := net.Pipe()
	select {
	case endpoint.incoming <- server:
		return client, nil
	case <-endpoint.done:
	case <-ctx.Done():
	}
	_ = server.Close()
	_ = client.Close()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, net.ErrClosed
}

type address string

func (a address) Network() string { return "in-process" }
func (a address) String() string  { return string(a) }

type listener struct {
	addr      address
	incoming  chan net.Conn
	done      chan struct{}
	ready     chan struct{}
	startOnce sync.Once
	closeOnce sync.Once
}

func (l *listener) Addr() net.Addr { return l.addr }

func (l *listener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return nil
}

func (l *listener) Accept() (net.Conn, error) {
	l.startOnce.Do(func() { close(l.ready) })
	select {
	case connection := <-l.incoming:
		return connection, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
