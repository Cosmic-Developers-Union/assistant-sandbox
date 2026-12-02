package main

import (
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"path"
	"strings"
	"time"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/instance"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/platform/network"
	vmnet "github.com/Cosmic-Developers-Union/assistant-sandbox/vm/net"
)

func configureDebianArchive(options *instance.Options) (func(), error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	gateway := netip.MustParseAddr("10.0.2.100")
	options.HostNetwork = network.Dialer{}
	options.Egress = vmnet.NewEgressPolicy(vmnet.EgressRule{
		Protocol: vmnet.ProtocolTCP, Prefix: netip.PrefixFrom(gateway, 32), PortMin: 80, PortMax: 80,
	})
	options.Egress.Gateway = gateway
	options.Egress.PortMap = map[uint16]uint16{80: uint16(listener.Addr().(*net.TCPAddr).Port)} //nolint:gosec // Bound TCP port.

	server := debianArchiveServer()
	go func() { _ = server.Serve(listener) }()
	return func() { _ = server.Close() }, nil
}

func debianArchiveServer() *http.Server {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) {
			request.Out.URL.Scheme = "https"
			request.Out.URL.Host = "deb.debian.org"
			request.Out.Host = "deb.debian.org"
			request.Out.Header.Del("Authorization")
			request.Out.Header.Del("Cookie")
		},
	}
	return &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    16 << 10,
		Handler: http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
			if !debianArchiveAllowed(request) {
				http.Error(response, "Debian archive requests only", http.StatusForbidden)
				return
			}
			proxy.ServeHTTP(response, request)
		}),
	}
}

func debianArchiveAllowed(request *http.Request) bool {
	access := request.URL.Path
	return (request.Method == http.MethodGet || request.Method == http.MethodHead) &&
		(strings.HasPrefix(access, "/debian/") || strings.HasPrefix(access, "/debian-security/")) &&
		path.Clean(access) == access && request.URL.RawQuery == "" && request.ContentLength == 0
}
