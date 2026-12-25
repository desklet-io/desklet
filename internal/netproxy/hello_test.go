package netproxy

import (
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func u16(n int) []byte { return []byte{byte(n >> 8), byte(n)} }

func vec16(b []byte) []byte { return append(u16(len(b)), b...) }

func ext(typ int, data []byte) []byte { return append(u16(typ), vec16(data)...) }

func sniExt(names ...string) []byte {
	list := make([]byte, 0, 64*len(names))
	for _, n := range names {
		list = append(list, 0)
		list = append(list, vec16([]byte(n))...)
	}
	return ext(extServerName, vec16(list))
}

func helloBody(exts ...[]byte) []byte {
	b := append([]byte{3, 3}, make([]byte, 32)...)
	b = append(b, 0)
	b = append(b, vec16([]byte{0x13, 0x01})...)
	b = append(b, 1, 0)
	return append(b, vec16(bytes.Join(exts, nil))...)
}

func handshake(typ byte, body []byte) []byte {
	return append([]byte{typ, byte(len(body) >> 16), byte(len(body) >> 8), byte(len(body))}, body...)
}

func record(typ byte, payload []byte) []byte {
	return append([]byte{typ, 3, 1, byte(len(payload) >> 8), byte(len(payload))}, payload...)
}

func hello(exts ...[]byte) []byte {
	return record(recordHandshake, handshake(handshakeHello, helloBody(exts...)))
}

func fragments(msg []byte, size int) []byte {
	var out []byte
	for len(msg) > 0 {
		n := min(size, len(msg))
		out = append(out, record(recordHandshake, msg[:n])...)
		msg = msg[n:]
	}
	return out
}

func clientHello(t *testing.T, name string) []byte {
	t.Helper()
	c, s := net.Pipe()
	defer s.Close()
	go func() {
		_ = tls.Client(c, &tls.Config{ServerName: name, InsecureSkipVerify: true}).Handshake()
		_ = c.Close()
	}()

	hdr := make([]byte, recordHeader)
	_, err := io.ReadFull(s, hdr)
	require.NoError(t, err)
	rec := make([]byte, recordHeader+(int(hdr[3])<<8|int(hdr[4])))
	copy(rec, hdr)
	_, err = io.ReadFull(s, rec[recordHeader:])
	require.NoError(t, err)
	return rec
}

func TestReadClientHello(t *testing.T) {
	t.Parallel()
	msg := handshake(handshakeHello, helloBody(sniExt("pypi.org")))
	noExts := append([]byte{3, 3}, make([]byte, 32)...)
	noExts = append(noExts, 0, 0, 2, 0x13, 0x01, 1, 0)
	padded := func(size int) []byte {
		m := handshake(handshakeHello, helloBody(sniExt("pypi.org"), ext(21, make([]byte, size-68))))
		require.Len(t, m, size)
		return m
	}

	tests := []struct {
		name    string
		in      []byte
		want    string
		wantErr error
	}{
		{"a real TLS client", clientHello(t, "Pkg.Test"), "pkg.test", nil},
		{"case and the root dot", hello(sniExt("PyPI.org.")), "pypi.org", nil},
		{"a hello over several records", fragments(msg, 7), "pypi.org", nil},
		{"no extensions", record(recordHandshake, handshake(handshakeHello, noExts)), "", errNoName},
		{"no server name", hello(ext(10, []byte{0, 2, 0, 29})), "", errNoName},
		{"an encrypted hello", hello(sniExt("pypi.org"), ext(extEncryptedName, []byte{0})), "", errECH},
		{"two names in one extension", hello(sniExt("pypi.org", "evil.example")), "", errBadHello},
		{"two server name extensions", hello(sniExt("pypi.org"), sniExt("evil.example")), "", errBadHello},
		{"a truncated extension list", record(recordHandshake, handshake(handshakeHello, helloBody(sniExt("pypi.org"))[:50])),
			"", errBadHello},
		{"bytes after the hello", record(recordHandshake, append(bytes.Clone(msg), 0)), "", errBadHello},
		{"another handshake message", record(recordHandshake, handshake(2, helloBody(sniExt("pypi.org")))), "",
			errBadHello},
		{"another record after the first", append(record(recordHandshake, msg[:10]), record(23, msg[10:])...), "",
			errBadHello},
		{"a record over the TLS limit", record(recordHandshake, make([]byte, maxRecord+1)), "", errBadHello},
		{"a hello at the size limit", fragments(padded(maxHello-10), maxRecord), "pypi.org", nil},
		{"a hello over the size limit", fragments(padded(maxHello-9), maxRecord), "", errBadHello},
		{"a hello whose length is over the limit", record(recordHandshake, []byte{handshakeHello, 1, 0, 0}), "",
			errBadHello},
		{"a truncated record", hello(sniExt("pypi.org"))[:30], "", io.ErrUnexpectedEOF},
		{"plain HTTP", []byte("GET / HTTP/1.1\r\nHost: pypi.org\r\n\r\n"), "", errNotTLS},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, name, err := readClientHello(bytes.NewReader(tt.in))
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, name)
			assert.Equal(t, tt.in, raw)
		})
	}
}

func TestValidName(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		want bool
	}{
		{"_dmarc.example-1.test", true},
		{"", false},
		{"evil.example\x1b[31m", false},
		{string(bytes.Repeat([]byte("a"), 254)), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, validName(tt.name))
		})
	}
}
