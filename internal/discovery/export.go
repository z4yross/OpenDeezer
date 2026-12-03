package discovery

import (
	"net"
	"syscall"
)

// The pieces of the responder that Connect v2 (internal/connect) builds its
// own rendezvous on: the same multicast group, on a port of its own, with the
// same socket options and the same idea of what a local address is.

// GroupIP is the admin-scoped IPv4 multicast group OpenDeezer uses on a LAN.
func GroupIP() net.IP { return append(net.IP(nil), groupIP...) }

// ReusePort is a net.ListenConfig.Control that lets several instances on one
// machine bind the same UDP port and all receive multicast.
func ReusePort(_, _ string, c syscall.RawConn) error { return setReusePort(c) }

// Broadcast is a net.ListenConfig.Control that allows sending to broadcast
// addresses.
func Broadcast(_, _ string, c syscall.RawConn) error { return setBroadcast(c) }

// MulticastInterfaces returns the interfaces that are up and multicast-capable.
func MulticastInterfaces() []net.Interface { return multicastInterfaces() }

// BroadcastAddrs returns the directed-broadcast address of every non-loopback
// IPv4 interface.
func BroadcastAddrs() []net.IP { return broadcastAddrs() }

// cgnat is 100.64.0.0/10: the addresses overlay networks hand out.
var cgnat = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// IsLocal reports whether ip is a loopback, private, link-local or
// carrier-grade NAT address: one that cannot be a host on the open internet.
func IsLocal(ip net.IP) bool { return ip != nil && (isLAN(ip) || cgnat.Contains(ip)) }
