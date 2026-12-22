package p2p

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"time"

	"github.com/tmc/go-iroh/dns"
	"github.com/tmc/go-iroh/endpointticket"
	"github.com/tmc/go-iroh/iroh"
	"github.com/tmc/go-iroh/key"
	"github.com/tmc/go-iroh/relay"
)

const (
	// How often the interface list is compared, so Wi-Fi, VPN and cable changes
	// reach the ticket and NAT traversal.
	localAddrInterval = 5 * time.Second
	// A comparison this late means that the computer was asleep.
	sleepGap = 30 * time.Second
)

type irohTransport struct {
	endpoint  *iroh.Endpoint
	publisher *iroh.PkarrPublisher
	stop      context.CancelFunc
	network   chan struct{} // connections may be dead
}

// BindIroh starts an endpoint on the public iroh relays and discovery service,
// the same ones the Rust app uses.
func BindIroh(ctx context.Context, secret [32]byte, alpns ...string) (Transport, error) {
	secretKey := key.NewSecretKey(secret)
	publisher, err := iroh.N0PkarrPublisher(secretKey, nil)
	if err != nil {
		return nil, err
	}
	resolver, err := iroh.N0PkarrResolver(nil)
	if err != nil {
		_ = publisher.Close()
		return nil, err
	}
	lookup := &iroh.AddressLookupServices{}
	lookup.AddPublisher(publisher)
	lookup.AddResolver(resolver)
	lookup.AddResolver(iroh.N0DNSAddressLookup(nil))
	endpoint, err := iroh.Bind(ctx,
		iroh.WithSecretKey(secretKey),
		iroh.WithALPNs(alpns...),
		iroh.WithRelayMode(relay.ModeDefault()),
		iroh.WithAddressLookup(lookup),
	)
	if err != nil {
		_ = publisher.Close()
		return nil, err
	}
	background, stop := context.WithCancel(context.Background())
	t := &irohTransport{endpoint: endpoint, publisher: publisher, stop: stop, network: make(chan struct{}, 1)}
	advertised, _ := t.advertiseLocal(nil)
	go func() {
		ticker := time.NewTicker(localAddrInterval)
		defer ticker.Stop()
		last := time.Now()
		for {
			select {
			case <-background.Done():
				return
			case <-ticker.C:
			}
			var changed bool
			advertised, changed = t.advertiseLocal(advertised)
			now := time.Now()
			slept := wasAsleep(last, now)
			last = now
			if changed || slept {
				slog.Info("p2p: the network may have changed", "addresses", changed, "slept", slept)
				t.endpoint.NetworkChange()
				select {
				case t.network <- struct{}{}:
				default:
				}
			}
		}
	}()
	// go-iroh leaves publishing to the application.
	go func() {
		for addr := range endpoint.WatchAddr().Stream(background) {
			lookup.Publish(dns.EndpointDataFromAddr(addr))
		}
	}()
	return t, nil
}

// BindLoopback is an endpoint only this machine can reach, for tests.
func BindLoopback(ctx context.Context, secret [32]byte, alpns ...string) (Transport, error) {
	endpoint, err := iroh.Bind(ctx,
		iroh.WithSecretKey(key.NewSecretKey(secret)),
		iroh.WithALPNs(alpns...),
		iroh.WithBindAddr(netip.MustParseAddrPort("127.0.0.1:0")),
	)
	if err != nil {
		return nil, err
	}
	return &irohTransport{endpoint: endpoint, stop: func() {}}, nil
}

// advertiseLocal offers the addresses of this machine's interfaces, so devices
// on one network connect without a relay. It returns the set now advertised.
func (t *irohTransport) advertiseLocal(previous map[netip.AddrPort]bool) (current map[netip.AddrPort]bool, changed bool) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return previous, false
	}
	current = localCandidates(addrs, t.endpoint.LocalAddr().Port())
	for addr := range current {
		if !previous[addr] {
			t.endpoint.AddExternalAddr(addr)
			changed = true
		}
	}
	for addr := range previous {
		if !current[addr] {
			t.endpoint.RemoveExternalAddr(addr)
			changed = true
		}
	}
	return current, changed
}

// wasAsleep compares wall clocks: the other one may stop during sleep.
func wasAsleep(last, now time.Time) bool { return now.Round(0).Sub(last.Round(0)) > sleepGap }

func (t *irohTransport) WatchNetwork(ctx context.Context, changed func()) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.network:
			changed()
		}
	}
}

func localCandidates(addrs []net.Addr, port uint16) map[netip.AddrPort]bool {
	out := map[netip.AddrPort]bool{}
	for _, addr := range addrs {
		network, ok := addr.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(network.IP)
		if ip = ip.Unmap(); ok && ip.IsGlobalUnicast() {
			out[netip.AddrPortFrom(ip, port)] = true
		}
	}
	return out
}

func (t *irohTransport) ID() string     { return t.endpoint.ID().String() }
func (t *irohTransport) Ticket() string { return endpointticket.Encode(t.endpoint.Addr()) }

func (t *irohTransport) WatchTicket(ctx context.Context, changed func()) {
	for range t.endpoint.WatchAddr().Stream(ctx) {
		changed()
	}
}

func (t *irohTransport) Dial(ctx context.Context, ticket, alpn string) (Conn, error) {
	addr, err := endpointticket.Decode(ticket)
	if err != nil {
		return nil, ErrInvalidAddress
	}
	conn, err := t.endpoint.Connect(ctx, addr, alpn)
	if err != nil {
		return nil, err
	}
	// Contrary to its documentation, Connect returns before the handshake when
	// it resumes a session (go-iroh 0.7.0). Until then nothing proves that the
	// peer is there, or who it is.
	select {
	case <-conn.HandshakeComplete():
		return irohConn{conn}, nil
	case <-conn.Context().Done():
		return nil, context.Cause(conn.Context())
	case <-ctx.Done():
		_ = conn.CloseWithError(1, "handshake")
		return nil, ctx.Err()
	}
}

func (t *irohTransport) Accept(ctx context.Context) (Attempt, error) {
	incoming, err := t.endpoint.AcceptIncoming(ctx)
	if err != nil {
		return nil, err
	}
	return irohAttempt{incoming}, nil
}

func (t *irohTransport) Close() error {
	t.stop()
	if t.publisher != nil {
		_ = t.publisher.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return t.endpoint.Shutdown(ctx)
}

// EndpointID is the id a device has with this secret key, online or not.
func EndpointID(secret [32]byte) string { return key.NewSecretKey(secret).Public().String() }

// ticketID is the endpoint a ticket names.
func ticketID(ticket string) (string, error) {
	addr, err := endpointticket.Decode(ticket)
	if err != nil {
		return "", ErrInvalidAddress
	}
	return addr.ID.String(), nil
}

type irohAttempt struct{ incoming *iroh.Incoming }

func (a irohAttempt) Handshake(ctx context.Context) (Conn, error) {
	accepting, err := a.incoming.Accept()
	if err != nil {
		return nil, err
	}
	conn, err := accepting.Connection(ctx)
	if err != nil {
		return nil, err
	}
	return irohConn{conn}, nil
}

type irohConn struct{ conn *iroh.Conn }

func (c irohConn) RemoteID() string      { return c.conn.RemoteID().String() }
func (c irohConn) ALPN() string          { return c.conn.ALPN() }
func (c irohConn) Done() <-chan struct{} { return c.conn.Context().Done() }
func (c irohConn) Close(code uint64, reason string) {
	_ = c.conn.CloseWithError(code, reason)
}

func (c irohConn) OpenStream(ctx context.Context) (Stream, error) {
	stream, err := c.conn.OpenStreamSync(ctx)
	if err != nil {
		return nil, err
	}
	return stream, nil
}

func (c irohConn) AcceptStream(ctx context.Context) (Stream, error) {
	stream, err := c.conn.AcceptStream(ctx)
	if err != nil {
		return nil, err
	}
	return stream, nil
}
