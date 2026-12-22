// Package p2p connects LowNotes devices directly. The rest of the app sees only
// Transport and Service; iroh.go is the single file that knows the library
// behind them.
package p2p

import (
	"context"
	"io"
	"time"
)

// Transport is an endpoint with a permanent identity that dials and accepts
// authenticated, encrypted connections.
type Transport interface {
	// ID is the endpoint id other devices know this vault by.
	ID() string
	// Ticket encodes the id and the current addresses.
	Ticket() string
	// WatchTicket reports address changes until ctx ends.
	WatchTicket(ctx context.Context, changed func())
	// WatchNetwork reports, until ctx ends, that connections may be dead: this
	// computer changed networks or was asleep.
	WatchNetwork(ctx context.Context, changed func())
	Dial(ctx context.Context, ticket, alpn string) (Conn, error)
	// Accept returns the next attempt; Handshake completes it, so a slow or
	// hostile peer never holds up the others.
	Accept(ctx context.Context) (Attempt, error)
	Close() error
}

type Attempt interface {
	Handshake(ctx context.Context) (Conn, error)
}

type Conn interface {
	// RemoteID is proven by the handshake, unlike ids written inside packets.
	RemoteID() string
	ALPN() string
	OpenStream(ctx context.Context) (Stream, error)
	AcceptStream(ctx context.Context) (Stream, error)
	// Done is closed once the connection ends, whoever ends it.
	Done() <-chan struct{}
	Close(code uint64, reason string)
}

type Stream interface {
	io.ReadWriter
	// CloseWrite tells the peer that nothing else follows.
	CloseWrite() error
	// CancelRead stops receiving; a stream is freed once both halves ended.
	CancelRead(code uint64)
	SetReadDeadline(t time.Time) error
	SetWriteDeadline(t time.Time) error
}
