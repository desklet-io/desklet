package netproxy

import (
	"fmt"
	"io"
	"strings"
)

const (
	recordHeader     = 5
	recordHandshake  = 22
	handshakeHello   = 1
	extServerName    = 0
	extEncryptedName = 0xfe0d
	maxRecord        = 1 << 14
	maxHello         = 1 << 15
)

type refusal string

func (r refusal) Error() string { return string(r) }

const (
	errNotTLS   refusal = "not a TLS connection"
	errBadHello refusal = "a malformed TLS hello"
	errNoName   refusal = "a TLS hello without a server name"
	errECH      refusal = "an encrypted TLS hello"
)

func readClientHello(r io.Reader) (raw []byte, name string, err error) {
	var msg []byte
	for {
		start := len(raw)
		raw = append(raw, make([]byte, recordHeader)...)
		if _, err = io.ReadFull(r, raw[start:]); err != nil {
			return nil, "", fmt.Errorf("read TLS record: %w", err)
		}

		hdr := raw[start:]
		if start == 0 && hdr[0] != recordHandshake {
			return nil, "", errNotTLS
		}
		size := int(hdr[3])<<8 | int(hdr[4])
		if hdr[0] != recordHandshake || hdr[1] != 3 || size == 0 || size > maxRecord || len(raw)+size > maxHello {
			return nil, "", errBadHello
		}

		raw = append(raw, make([]byte, size)...)
		if _, err = io.ReadFull(r, raw[start+recordHeader:]); err != nil {
			return nil, "", fmt.Errorf("read TLS record: %w", err)
		}
		msg = append(msg, raw[start+recordHeader:]...)

		if len(msg) < 4 {
			continue
		}
		if msg[0] != handshakeHello {
			return nil, "", errBadHello
		}
		end := 4 + (int(msg[1])<<16 | int(msg[2])<<8 | int(msg[3]))
		switch {
		case end > maxHello || len(msg) > end:
			return nil, "", errBadHello
		case len(msg) == end:
			name, err = serverName(msg[4:])
			return raw, name, err
		}
	}
}

func serverName(hello []byte) (string, error) {
	c := &cursor{b: hello}
	c.next(2 + 32)
	c.vec(1)
	c.vec(2)
	c.vec(1)
	if !c.bad && len(c.b) == 0 {
		return "", errNoName
	}
	exts := c.vec(2)
	if c.bad || len(c.b) != 0 {
		return "", errBadHello
	}

	var name string
	for len(exts.b) > 0 {
		typ := exts.num(2)
		data := exts.vec(2)
		switch {
		case exts.bad:
			return "", errBadHello
		case typ == extEncryptedName:
			return "", errECH
		case typ == extServerName && name != "":
			return "", errBadHello
		case typ == extServerName:
			n, err := hostName(data)
			if err != nil {
				return "", err
			}
			name = n
		}
	}
	if name == "" {
		return "", errNoName
	}
	return name, nil
}

func hostName(ext *cursor) (string, error) {
	list := ext.vec(2)
	typ := list.num(1)
	host := list.vec(2)
	if host.bad || len(ext.b) != 0 || len(list.b) != 0 || typ != 0 || len(host.b) == 0 {
		return "", errBadHello
	}
	return normalizeHost(string(host.b)), nil
}

type cursor struct {
	b   []byte
	bad bool
}

func (c *cursor) next(n int) []byte {
	if c.bad || n > len(c.b) {
		c.bad = true
		return nil
	}
	v := c.b[:n]
	c.b = c.b[n:]
	return v
}

func (c *cursor) num(size int) int {
	n := 0
	for _, b := range c.next(size) {
		n = n<<8 | int(b)
	}
	return n
}

func (c *cursor) vec(size int) *cursor {
	v := c.next(c.num(size))
	return &cursor{b: v, bad: c.bad}
}

func validName(s string) bool {
	return s != "" && len(s) <= 253 && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '.' && r != '_'
	})
}
