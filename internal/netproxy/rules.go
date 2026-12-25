package netproxy

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
)

const (
	NetworkModel      = "model"
	NetworkRegistries = "registries"
	NetworkOpen       = "open"
)

var webPorts = []int{443, 80}

var registryDomains = []string{
	"registry.npmjs.org", "registry.yarnpkg.com",
	"pypi.org", "files.pythonhosted.org",
	"proxy.golang.org", "sum.golang.org",
	"crates.io", "index.crates.io", "static.crates.io",
	"rubygems.org",
	"repo.maven.apache.org", "repo1.maven.org", "plugins.gradle.org",
	"github.com", "codeload.github.com", "objects.githubusercontent.com", "raw.githubusercontent.com",
}

var refusedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("168.63.129.16/32"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("::ffff:0:0:0/96"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("fec0::/10"),
}

// Rule.Ports nil allows any port.
type Rule struct {
	Domains []string
	Ports   []int
	Any     bool
}

func RuleFor(network string, extra []string) (Rule, error) {
	switch network {
	case NetworkModel:
		return Rule{Domains: slices.Clone(extra), Ports: webPorts}, nil
	case NetworkRegistries:
		return Rule{Domains: append(slices.Clone(registryDomains), extra...), Ports: webPorts}, nil
	case NetworkOpen:
		return Rule{Any: true}, nil
	}
	return Rule{}, fmt.Errorf("unknown network rule %q", network)
}

func (r Rule) AllowsHost(host string) bool {
	if r.Any {
		return true
	}

	host = normalizeHost(host)
	for _, d := range r.Domains {
		if suffix, ok := strings.CutPrefix(d, "*."); ok {
			if strings.HasSuffix(host, "."+suffix) {
				return true
			}
			continue
		}
		if host == d {
			return true
		}
	}
	return false
}

func (r Rule) AllowsPort(port int) bool {
	return r.Ports == nil || slices.Contains(r.Ports, port)
}

func PublicAddr(a netip.Addr) bool {
	local, err := localPrefixes()
	return publicAddr(a, local, err)
}

func publicAddr(a netip.Addr, local []netip.Prefix, localErr error) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsLoopback() || a.IsUnspecified() || a.IsPrivate() || a.IsMulticast() ||
		a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast() {
		return false
	}

	for _, p := range refusedPrefixes {
		if p.Contains(a) {
			return false
		}
	}

	// this computer's own addresses and its link's neighbors (routers, NAS, printers) are not the internet
	if localErr != nil {
		return false
	}
	for _, p := range local {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

func localPrefixes() ([]netip.Prefix, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("list interface addresses: %w", err)
	}

	var prefixes []netip.Prefix
	for _, ia := range addrs {
		n, ok := ia.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(n.IP)
		if !ok {
			continue
		}
		ones, bits := n.Mask.Size()
		if bits == 0 {
			continue
		}
		ip = ip.Unmap()
		if bits == 128 && ip.Is4() {
			ones -= 96
		}
		if p, err := ip.Prefix(ones); err == nil {
			prefixes = append(prefixes, p)
		}
	}
	return prefixes, nil
}

func normalizeHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(host), ".")
}
