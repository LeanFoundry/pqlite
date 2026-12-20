package peerlink

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// DefaultPath is the URL path of the peer link endpoint.
const DefaultPath = "/raft/v1"

// Carrier names used in Addr.Carrier and in Stats.
const (
	CarrierH2C = "h2c"
	CarrierWS  = "ws"
	CarrierWSS = "wss"
)

const nonVoterSuffix = "#nonvoter"

// Addr is a parsed peer address.
type Addr struct {
	Raw      string // as listed, without #nonvoter
	Carrier  string // "h2c", "ws", "wss"
	URL      string // normalized URL used to dial
	NonVoter bool
}

// ParseAddr accepts a bare host:port (h2c), h2c://host:port[/path],
// ws://host[:port][/path] and wss://host[:port][/path], each optionally
// followed by #nonvoter. An empty path becomes DefaultPath.
func ParseAddr(s string) (Addr, error) {
	var a Addr
	s = strings.TrimSpace(s)
	if strings.HasSuffix(s, nonVoterSuffix) {
		a.NonVoter = true
		s = strings.TrimSuffix(s, nonVoterSuffix)
	}
	if s == "" {
		return Addr{}, errors.New("peerlink: empty address")
	}
	if strings.ContainsAny(s, "#?") {
		return Addr{}, fmt.Errorf("peerlink: address %q: only the #nonvoter suffix is allowed after the host", s)
	}
	a.Raw = s

	rest := s
	scheme := CarrierH2C
	if i := strings.Index(s, "://"); i >= 0 {
		scheme = strings.ToLower(s[:i])
		rest = s[i+3:]
	}
	switch scheme {
	case CarrierH2C, CarrierWS, CarrierWSS:
	default:
		return Addr{}, fmt.Errorf("peerlink: address %q: unsupported scheme %q", s, scheme)
	}
	a.Carrier = scheme

	hostport, path := rest, ""
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		hostport, path = rest[:i], rest[i:]
	}
	if hostport == "" {
		return Addr{}, fmt.Errorf("peerlink: address %q: missing host", s)
	}
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		if scheme == CarrierH2C {
			return Addr{}, fmt.Errorf("peerlink: address %q: want host:port: %w", s, err)
		}
		// ws and wss may omit the port.
		host, port = strings.Trim(hostport, "[]"), ""
		if host == "" || strings.ContainsAny(host, " ") || strings.Count(hostport, ":") > 1 && !strings.HasPrefix(hostport, "[") {
			return Addr{}, fmt.Errorf("peerlink: address %q: bad host", s)
		}
	}
	if host == "" {
		return Addr{}, fmt.Errorf("peerlink: address %q: missing host", s)
	}
	if port != "" {
		n := 0
		for _, c := range port {
			if c < '0' || c > '9' {
				n = -1
				break
			}
			n = n*10 + int(c-'0')
			if n > 65535 {
				n = -1
				break
			}
		}
		if n <= 0 {
			return Addr{}, fmt.Errorf("peerlink: address %q: bad port %q", s, port)
		}
	}
	if path == "" || path == "/" {
		path = DefaultPath
	}
	if strings.ContainsAny(path, " ") {
		return Addr{}, fmt.Errorf("peerlink: address %q: bad path", s)
	}

	hp := host
	if strings.Contains(host, ":") {
		hp = "[" + host + "]"
	}
	if port != "" {
		hp += ":" + port
	}
	u := url.URL{Host: hp, Path: path}
	switch scheme {
	case CarrierH2C:
		u.Scheme = "http"
	default:
		u.Scheme = scheme
	}
	a.URL = u.String()
	return a, nil
}

// hostOf returns the host part of an address in host:port form, for rate
// limiting and the failure callback.
func hostOf(remote string) string {
	if h, _, err := net.SplitHostPort(remote); err == nil {
		return h
	}
	return remote
}
