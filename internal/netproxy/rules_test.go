package netproxy

import (
	"errors"
	"net"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRuleFor(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		network string
		extra   []string
		host    string
		port    int
		want    bool
	}{
		{"model refuses any name", NetworkModel, nil, "registry.npmjs.org", 443, false},
		{"model allows the runtime's extra names", NetworkModel, []string{"*.vendor.example"}, "api.vendor.example", 443,
			true},
		{"a wildcard does not match the apex", NetworkModel, []string{"*.vendor.example"}, "vendor.example", 443, false},
		{"a wildcard does not match a lookalike", NetworkModel, []string{"*.vendor.example"}, "evilvendor.example", 443,
			false},
		{"registries allow a registry", NetworkRegistries, nil, "pypi.org", 443, true},
		{"names match without case and the root dot", NetworkRegistries, nil, "PyPI.org.", 80, true},
		{"registries refuse other names", NetworkRegistries, nil, "example.com", 443, false},
		{"registries refuse port 22", NetworkRegistries, nil, "github.com", 22, false},
		{"open allows any name on port 22", NetworkOpen, nil, "example.com", 22, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, err := RuleFor(tt.network, tt.extra)
			require.NoError(t, err)
			assert.Equal(t, tt.want, r.AllowsHost(tt.host) && r.AllowsPort(tt.port))
		})
	}

	_, err := RuleFor("anything", nil)
	require.Error(t, err)
}

func TestPublicAddr(t *testing.T) {
	t.Parallel()
	tests := []struct {
		addr string
		want bool
	}{
		{"127.0.0.1", false},
		{"10.0.0.1", false},
		{"169.254.169.254", false},
		{"100.100.100.200", false},
		{"168.63.129.16", false},
		{"168.63.129.17", true},
		{"0.0.0.0", false},
		{"224.0.0.1", false},
		{"::1", false},
		{"::ffff:10.0.0.1", false},
		{"fd00:ec2::254", false},
		{"fe80::1", false},
		{"64:ff9b::a00:1", false},
		{"::a9fe:a9fe", false},
		{"::ffff:0:5db8:d822", false},
		{"2002:a9fe:a9fe::1", false},
		{"2001:0:4136:e378::1", false},
		{"fec0::1", false},
		{"93.184.216.34", true},
		{"2606:4700::1111", true},
	}
	for _, tt := range tests {
		t.Run(tt.addr, func(t *testing.T) {
			assert.Equal(t, tt.want, PublicAddr(netip.MustParseAddr(tt.addr)))
		})
	}

	addrs, err := net.InterfaceAddrs()
	require.NoError(t, err)
	for _, ia := range addrs {
		if n, ok := ia.(*net.IPNet); ok {
			assert.False(t, PublicAddr(netip.MustParseAddr(n.IP.String())), "own address %s", n.IP)
		}
	}
}

func TestPublicAddr_local(t *testing.T) {
	t.Parallel()
	tests := []struct {
		local string
		addr  string
		want  bool
	}{
		{"2001:db8:1:2::abcd/64", "2001:db8:1:2::1", false},
		{"2001:db8:1:2::abcd/64", "2001:db8:1:3::1", true},
		{"203.0.113.5/24", "203.0.113.7", false},
	}
	for _, tt := range tests {
		t.Run(tt.local+" "+tt.addr, func(t *testing.T) {
			local := []netip.Prefix{netip.MustParsePrefix(tt.local)}
			assert.Equal(t, tt.want, publicAddr(netip.MustParseAddr(tt.addr), local, nil))
		})
	}

	t.Run("unknown interfaces", func(t *testing.T) {
		assert.False(t, publicAddr(netip.MustParseAddr("93.184.216.34"), nil, errors.New("no interfaces")))
	})
}
