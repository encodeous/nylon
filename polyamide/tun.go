package polyamide

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sync/atomic"
)

// maxT2MPacketSize is the largest packet a T2M read keeps: what a large buffer
// holds. Larger packets are dropped.
const maxT2MPacketSize = LargeBufferSize - Headroom - Tailroom

var ErrInvalidTUNRead = errors.New("invalid TUN read")

// GROTUN is implemented by TUN devices that coalesce written TCP packets with GRO.
type GROTUN interface {
	GRO() bool
}

// UDPGROTUN is implemented by TUN devices that can also coalesce UDP packets.
type UDPGROTUN interface {
	UDPGRO() bool
}

// A TUN read error with NeededBufferSize reports a packet dropped because it did
// not fit its buffer. Reads continue; T2MReader grows its buffers for later packets.
type bufferTooSmall interface {
	NeededBufferSize() int
}

// T2MReader reads T2M packets from a TUN into pooled buffers and hands each
// packet's Buffer to the caller. One goroutine uses it; it starts none.
type T2MReader struct {
	dev     TUNDevice
	mtu     atomic.Int64
	slots   []*Buffer // one buffer per read slot, refilled after it is handed on
	bufs    [][]byte
	sizes   []int
	packets []Packet
}

// NewT2MReader prepares read slots for the TUN's batch size and MTU.
func NewT2MReader(dev TUNDevice) (*T2MReader, error) {
	count := dev.BatchSize()
	if count <= 0 {
		return nil, fmt.Errorf("%w: batch size %d", ErrInvalidTUNRead, count)
	}
	r := &T2MReader{dev: dev, slots: make([]*Buffer, count), bufs: make([][]byte, count), sizes: make([]int, count), packets: make([]Packet, 0, count)}
	mtu, err := dev.MTU()
	if err != nil || mtu <= 0 {
		mtu = maxT2MPacketSize
	}
	r.SetMTU(mtu)
	return r, nil
}

// SetMTU sizes later reads for packets up to mtu bytes. It is safe to call from
// any goroutine.
func (r *T2MReader) SetMTU(mtu int) { r.mtu.Store(int64(min(max(mtu, 0), maxT2MPacketSize))) }

// grow sizes later reads for packets up to size bytes, if they are not already.
func (r *T2MReader) grow(size int) {
	size = min(size, maxT2MPacketSize)
	for {
		mtu := r.mtu.Load()
		if int64(size) <= mtu || r.mtu.CompareAndSwap(mtu, int64(size)) {
			return
		}
	}
}

// Read reads one batch from the TUN. The caller owns the returned packets'
// buffers; the packets slice is reused by the next Read. Like io.Reader, Read can
// return packets and an error together: handle the packets first.
func (r *T2MReader) Read() ([]Packet, error) {
	clear(r.packets)
	r.packets = r.packets[:0]
	mtu := int(r.mtu.Load())
	for i, slot := range r.slots {
		// Fill empty slots, and resize slots whose class no longer matches the MTU.
		if slot == nil || slot.MaxPacketSize() < mtu || (slot.class > classSmall && bufferClassSizes[slot.class-1] >= Headroom+mtu+Tailroom) {
			slot.Release()
			slot = GetBuffer(mtu)
			r.slots[i] = slot
		}
		r.bufs[i] = slot.Bytes()
	}
	n, err := r.dev.Read(r.bufs, r.sizes, Headroom)
	if n < 0 || n > len(r.slots) {
		return nil, fmt.Errorf("%w: %d packets", ErrInvalidTUNRead, n)
	}
	for i, size := range r.sizes[:n] {
		if size < 0 || Headroom+size > len(r.bufs[i]) {
			for _, p := range r.packets {
				p.Buffer.Release()
			}
			clear(r.packets)
			r.packets = r.packets[:0]
			return nil, fmt.Errorf("%w: packet size %d", ErrInvalidTUNRead, size)
		}
		if size == 0 {
			continue
		}
		b := r.slots[i]
		b.n = size
		if !b.TrimIP() {
			// A TUN that truncates (Windows) leaves a header that declares
			// more than the buffer holds: grow for the packets that follow.
			if declared := declaredIPLen(b.Packet()); declared > size {
				r.grow(declared)
			}
			continue // reuse the slot
		}
		if len(b.Packet()) > b.MaxPacketSize() {
			// The packet uses the Tailroom the transport needs.
			if len(b.Packet()) > maxT2MPacketSize {
				continue
			}
			b = CopyBuffer(b.Packet())
		} else {
			r.slots[i] = nil
		}
		r.packets = append(r.packets, Packet{Buffer: b})
	}
	var tooSmall bufferTooSmall
	if errors.As(err, &tooSmall) {
		r.grow(tooSmall.NeededBufferSize())
		err = nil
	}
	return r.packets, err
}

// declaredIPLen returns the length an IP header declares, or 0.
func declaredIPLen(p []byte) int {
	switch {
	case len(p) >= 4 && p[0]>>4 == 4:
		return int(binary.BigEndian.Uint16(p[2:4]))
	case len(p) >= 6 && p[0]>>4 == 6:
		return 40 + int(binary.BigEndian.Uint16(p[4:6]))
	}
	return 0
}

// M2TBatch collects M2T packets for one goroutine and writes them to the TUN in
// one call. Its zero value is ready to use.
type M2TBatch struct {
	buffers []*Buffer
	bufs    [][]byte
	flows   map[flowKey]int // packets per flow, for GRO head promotion
}

// Add queues a packet for the TUN and owns its Buffer.
func (b *M2TBatch) Add(buf *Buffer) { b.buffers = append(b.buffers, buf) }

// Write writes the queued packets to the TUN in one call, releases their
// buffers, and empties the batch. When the TUN coalesces with GRO, the first
// packet of each flow with more packets in the batch is first moved to a large
// buffer, so the TUN can coalesce the rest of its flow into it.
func (b *M2TBatch) Write(dev TUNDevice) error {
	if len(b.buffers) == 0 {
		return nil
	}
	if gro, ok := dev.(GROTUN); ok && gro.GRO() {
		udp, ok := dev.(UDPGROTUN)
		b.promoteHeads(ok && udp.UDPGRO())
	}
	for _, buf := range b.buffers {
		b.bufs = append(b.bufs, buf.data[:Headroom+buf.n])
	}
	// Implementations disagree on the count they return: Linux reports bytes.
	_, err := dev.Write(b.bufs, Headroom)
	for _, buf := range b.buffers {
		buf.Release()
	}
	clear(b.buffers)
	clear(b.bufs)
	b.buffers, b.bufs = b.buffers[:0], b.bufs[:0]
	return err
}

// promoteHeads moves the first packet of every flow with more than one packet
// into a large buffer.
func (b *M2TBatch) promoteHeads(udp bool) {
	if b.flows == nil {
		b.flows = make(map[flowKey]int)
	}
	defer clear(b.flows)
	for _, buf := range b.buffers {
		if key, ok := flowOf(buf.Packet(), udp); ok {
			b.flows[key]++
		}
	}
	for i, buf := range b.buffers {
		key, ok := flowOf(buf.Packet(), udp)
		if !ok || b.flows[key] < 2 {
			continue
		}
		b.flows[key] = 0 // later packets of the flow coalesce into this one
		if !buf.Large() {
			large := GetLargeBuffer()
			large.n = copy(large.data[Headroom:], buf.Packet())
			buf.Release()
			b.buffers[i] = large
		}
	}
}

// flowKey identifies packets the TUN can coalesce: one TCP or UDP flow.
type flowKey struct {
	src, dst     [16]byte
	sport, dport uint16
	proto        uint8
	v6           bool
}

// flowOf returns the flow of a packet Linux GRO can coalesce: TCP with a
// payload, or UDP when udp is set. IPv4 options, fragments and IPv6 extension
// headers are not coalesced.
func flowOf(p []byte, udp bool) (flowKey, bool) {
	var k flowKey
	var ports []byte
	switch {
	case len(p) >= 20 && p[0] == 0x45:
		if binary.BigEndian.Uint16(p[6:8])&0x3fff != 0 {
			return k, false
		}
		k.proto = p[9]
		copy(k.src[:], p[12:16])
		copy(k.dst[:], p[16:20])
		ports = p[20:]
	case len(p) >= 44 && p[0]>>4 == 6:
		k.v6, k.proto = true, p[6]
		copy(k.src[:], p[8:24])
		copy(k.dst[:], p[24:40])
		ports = p[40:]
	default:
		return k, false
	}
	switch {
	case k.proto == 6 && len(ports) >= 20:
		// A TCP segment without payload (a pure ACK) is not coalesced.
		if len(ports) <= int(ports[12]>>4)*4 {
			return k, false
		}
	case k.proto == 17 && udp && len(ports) > 8:
	default:
		return k, false
	}
	k.sport, k.dport = binary.BigEndian.Uint16(ports[0:2]), binary.BigEndian.Uint16(ports[2:4])
	return k, true
}
