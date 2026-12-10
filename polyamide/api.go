// Package polyamide defines the packet transport API.
package polyamide

import (
	"context"
	"errors"
	"time"
)

var (
	ErrClosed          = errors.New("transport closed")
	ErrStarted         = errors.New("transport already started")
	ErrNotStarted      = errors.New("transport not started")
	ErrInvalidKey      = errors.New("invalid transport key")
	ErrInvalidHandle   = errors.New("foreign or retired transport handle")
	ErrInvalidEndpoint = errors.New("invalid transport endpoint")
	ErrMessageTooLarge = errors.New("control message too large")
	ErrUnsupported     = errors.New("unsupported transport feature")
	ErrNoEndpoint      = errors.New("peer has no configured endpoint")
)

// Peers are compared by identity. Transport implementations must use pointers, and
// PreparePeer returns a new handle when a peer's public key changes.
type Peer interface {
	Transport() Transport
	ID() string
	PublicKey() PublicKey
}

// Endpoints are created by their transport. Nil selects the peer's configured endpoints.
type Endpoint interface {
	Address() string
}

const KeySize = 32

type PublicKey [KeySize]byte
type PrivateKey [KeySize]byte

// PresharedKey is a symmetric secret mixed into the handshake. The zero key means none.
type PresharedKey [KeySize]byte

// Changing a peer's PresharedKey keeps its handle and takes effect from the next handshake,
// which the transport starts promptly.
type PeerConfig struct {
	ID           string
	PublicKey    PublicKey
	PresharedKey PresharedKey
	Passive      bool
}

// The transport owns Payload. Copy it to keep it after the callback returns.
type ControlMessage struct {
	Payload  []byte
	From     Peer
	Endpoint Endpoint
}

// Transports can call callbacks at the same time. Do not change peer configuration,
// call Start or Close, or wait for Nylon's dispatcher from a callback.
type Hooks struct {
	// NewL2MHandler returns the handler for one receiving goroutine. Transports
	// call it before that goroutine's first packet; WireGuard calls it once per peer.
	NewL2MHandler func() L2MHandler
	Control       func(ControlMessage)
	// EndpointLearned reports a packet from a peer at an endpoint that the peer
	// was not configured with, such as after the peer roams.
	EndpointLearned func(peer Peer, endpoint Endpoint)
}

// L2MHandler takes L2M packets (received by a link) into the mesh, for one transport goroutine,
// so it is never called concurrently. Handle owns every packet's Buffer: it must
// hand each one on or Release it. The packets slice is borrowed until Handle returns.
type L2MHandler interface {
	Handle(packets []Packet)
}

// L2MHandlerFunc adapts a function to an L2MHandler.
type L2MHandlerFunc func(packets []Packet)

func (f L2MHandlerFunc) Handle(packets []Packet) { f(packets) }

// Byte counts include transport headers and reset when a peer handle is replaced.
type PeerStats struct {
	Peer              Peer
	LastReceived      time.Time
	LastHandshake     time.Time
	TxBytes           uint64
	RxBytes           uint64
	PreferredEndpoint Endpoint
	Keepalive         time.Duration
}

// The caller can reuse control payloads after SendControl returns.
type Transport interface {
	PrepareEndpoint(context.Context, string) (Endpoint, error)
	// Cancelling the context stops the transport. Start does not wait for peers to connect.
	Start(context.Context, Hooks) error
	// The transport keeps replaced peer handles until RemovePeer.
	PreparePeer(context.Context, PeerConfig) (Peer, error)
	// SetEndpoints replaces the peer's addresses. The first is the default for packets
	// sent without an endpoint. An empty list allows passive roaming.
	SetEndpoints(context.Context, Peer, []Endpoint) error
	RemovePeer(context.Context, Peer) error
	// ControlMTU reports payload capacity, not discovered path MTU.
	ControlMTU(Peer, Endpoint) (int, error)
	SendControl(context.Context, Peer, Endpoint, []byte) error
	// NewM2LSubmitter returns an M2LSubmitter for one goroutine.
	NewM2LSubmitter() M2LSubmitter
	// Peers returns statistics owned by the caller. Values may be read at different times.
	Peers() []PeerStats
	// SetTUNMTU reports the TUN interface MTU. It can be called before Start.
	SetTUNMTU(mtu int)
	// Close waits for transport workers and callbacks, even if startup failed.
	Close() error
}

// M2LSubmitter takes M2L packets (from the mesh) to a link, for one goroutine, so it is never
// called concurrently. The transport sends them after Submit returns.
// Submit owns every packet's Buffer, even when it returns an error. The packets
// slice is borrowed until Submit returns.
type M2LSubmitter interface {
	Submit(context.Context, []M2LPacket) error
}

type M2LPacket struct {
	Buffer   *Buffer
	To       Peer
	Endpoint Endpoint
}
