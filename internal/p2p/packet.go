package p2p

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// Error is a message the interface translates, like the Rust app's.
type Error string

func (e Error) Error() string { return string(e) }

const (
	ErrInvalidAddress  = Error("errors.invalidDeviceAddress")
	ErrInvalidPairCode = Error("errors.invalidPairCode")
	ErrInvalidResponse = Error("errors.invalidPairResponse")
	ErrPairFailed      = Error("errors.pairFailed")
	ErrPairRejected    = Error("errors.pairRejected")
	ErrPairTimeout     = Error("errors.pairTimeout")
	ErrPacketTooLarge  = Error("errors.packetReceivedTooLarge")
	errSendTooLarge    = Error("errors.packetTooLarge")
	ErrUnavailable     = Error("errors.networkUnavailable")
)

const (
	maxPacketBytes = 24 << 20
	// The only packet an unknown device may send is a small pairing request.
	maxUnauthenticatedPacketBytes = 16 << 10
	packetReadTimeout             = 180 * time.Second
	firstPacketTimeout            = 30 * time.Second
)

// Packet is one message in the JSON form Rust's serde gives the enum:
// {"Kind": body}, or just "Kind" for a variant without fields.
type Packet struct {
	Kind string
	Body json.RawMessage
}

func newPacket(kind string, body any) (Packet, error) {
	if body == nil {
		return Packet{Kind: kind}, nil
	}
	raw, err := json.Marshal(body)
	return Packet{Kind: kind, Body: raw}, err
}

func (p Packet) MarshalJSON() ([]byte, error) {
	if p.Body == nil {
		return json.Marshal(p.Kind)
	}
	return json.Marshal(map[string]json.RawMessage{p.Kind: p.Body})
}

func (p *Packet) UnmarshalJSON(data []byte) error {
	if json.Unmarshal(data, &p.Kind) == nil && p.Kind != "" {
		p.Body = nil
		return nil
	}
	var variant map[string]json.RawMessage
	if err := json.Unmarshal(data, &variant); err != nil {
		return err
	}
	if len(variant) != 1 {
		return errors.New("a packet has exactly one kind")
	}
	for kind, body := range variant {
		p.Kind, p.Body = kind, body
	}
	return nil
}

// sendPacket writes a 4-byte big-endian length and the JSON.
func sendPacket(w io.Writer, kind string, body any) error {
	packet, err := newPacket(kind, body)
	if err != nil {
		return err
	}
	data, err := json.Marshal(packet)
	if err != nil {
		return err
	}
	if len(data) > maxPacketBytes {
		return errSendTooLarge
	}
	framed := binary.BigEndian.AppendUint32(make([]byte, 0, len(data)+4), uint32(len(data)))
	_, err = w.Write(append(framed, data...))
	return err
}

// recvPacket reads one packet, refusing it before allocating when it is larger
// than limit, and giving up when the peer stalls.
func recvPacket(stream Stream, limit int, timeout time.Duration) (Packet, error) {
	var packet Packet
	if err := stream.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		return packet, err
	}
	var header [4]byte
	if _, err := io.ReadFull(stream, header[:]); err != nil {
		return packet, fmt.Errorf("packet header: %w", err)
	}
	size := binary.BigEndian.Uint32(header[:])
	if uint64(size) > uint64(limit) {
		return packet, ErrPacketTooLarge
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(stream, data); err != nil {
		return packet, fmt.Errorf("packet body: %w", err)
	}
	return packet, json.Unmarshal(data, &packet)
}

func isTimeout(err error) bool {
	var timeout interface{ Timeout() bool }
	return errors.Is(err, os.ErrDeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout()
}

func unmarshal(packet Packet, body any) error { return json.Unmarshal(packet.Body, body) }
