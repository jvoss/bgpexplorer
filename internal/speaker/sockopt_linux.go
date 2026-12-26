package speaker

import (
	"fmt"
	"net/netip"
	"syscall"

	"golang.org/x/sys/unix"
)

// setMD5 installs a TCP MD5 key for a peer or range on a socket. An empty
// password removes the key.
func setMD5(fd int, peer netip.Prefix, password string, v6Socket bool) error {
	sig := &unix.TCPMD5Sig{
		Flags:     unix.TCP_MD5SIG_FLAG_PREFIX,
		Prefixlen: uint8(peer.Bits()),    //nolint:gosec // 0..128
		Keylen:    uint16(len(password)), //nolint:gosec // validated to at most 80
	}
	copy(sig.Key[:], password)
	addr := peer.Addr()
	if v6Socket {
		sig.Addr.Family = unix.AF_INET6
		b := addr.As16() // The kernel counts the length of an IPv4 range within IPv4.
		// sockaddr_in6: port (2), flowinfo (4), then the address.
		copy(sig.Addr.Data[6:], b[:])
	} else {
		sig.Addr.Family = unix.AF_INET
		b := addr.As4()
		copy(sig.Addr.Data[2:], b[:]) // sockaddr_in: port (2), then the address.
	}
	if err := unix.SetsockoptTCPMD5Sig(fd, unix.IPPROTO_TCP, unix.TCP_MD5SIG_EXT, sig); err != nil {
		return fmt.Errorf("set TCP MD5 key for %s: %w", peer, err)
	}
	return nil
}

// setGTSM accepts only packets that arrive with a TTL no lower than
// 255-hops+1, and sends with TTL 255.
func setGTSM(fd int, v6Peer bool, hops uint8) error {
	minTTL := 256 - int(hops)
	level, ttlOpt, minOpt := unix.IPPROTO_IP, unix.IP_TTL, unix.IP_MINTTL
	if v6Peer {
		level, ttlOpt, minOpt = unix.IPPROTO_IPV6, unix.IPV6_UNICAST_HOPS, unix.IPV6_MINHOPCOUNT
	}
	if err := unix.SetsockoptInt(fd, level, ttlOpt, 255); err != nil {
		return fmt.Errorf("set TTL: %w", err)
	}
	if err := unix.SetsockoptInt(fd, level, minOpt, minTTL); err != nil {
		return fmt.Errorf("set minimum TTL: %w", err)
	}
	return nil
}

// withFD runs f on the file descriptor behind a connection or listener.
func withFD(c syscall.Conn, f func(fd int) error) error {
	raw, err := c.SyscallConn()
	if err != nil {
		return fmt.Errorf("get raw connection: %w", err)
	}
	var inner error
	if err := raw.Control(func(fd uintptr) { inner = f(int(fd)) }); err != nil {
		return fmt.Errorf("control socket: %w", err)
	}
	return inner
}
