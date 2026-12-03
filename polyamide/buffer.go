package polyamide

import (
	"fmt"
	"sync"
)

const (
	// Headroom is kept before every packet in a Buffer for a transport header
	// (WireGuard: 16 bytes) or a TUN header (virtio-net: 10 bytes).
	Headroom = 16
	// Tailroom is kept after every packet for a transport's padding and
	// authentication tag (WireGuard: up to 31 bytes).
	Tailroom = 32

	SmallBufferSize  = 2 << 10  // a 1,500-byte packet
	MediumBufferSize = 16 << 10 // a 9,000-byte jumbo packet
	LargeBufferSize  = 64 << 10 // a GSO or GRO packet
)

type bufferClass uint8

const (
	classSmall bufferClass = iota
	classMedium
	classLarge
	numBufferClasses
)

var bufferClassSizes = [numBufferClasses]int{SmallBufferSize, MediumBufferSize, LargeBufferSize}

// One pool per class, shared by the whole process.
var bufferPools [numBufferClasses]sync.Pool

func init() {
	for class := range bufferPools {
		size := bufferClassSizes[class]
		bufferPools[class].New = func() any {
			return &Buffer{data: make([]byte, size), class: bufferClass(class)}
		}
	}
}

// Buffer holds one packet at offset Headroom, with Tailroom after its largest
// packet. It has exactly one owner: passing a Buffer to a call hands it over, and
// the owner must pass it on or Release it.
type Buffer struct {
	data  []byte // the whole buffer; len(data) is the class size
	n     int    // packet length
	class bufferClass
}

// GetBuffer returns an empty buffer from the smallest class that fits a packet
// of size bytes. It panics if no class fits.
func GetBuffer(size int) *Buffer {
	for class, classSize := range bufferClassSizes {
		if Headroom+size+Tailroom <= classSize {
			return getBuffer(bufferClass(class))
		}
	}
	panic(fmt.Sprintf("polyamide: no buffer fits a %d-byte packet", size))
}

// GetLargeBuffer returns an empty buffer from the largest class.
func GetLargeBuffer() *Buffer { return getBuffer(classLarge) }

func getBuffer(class bufferClass) *Buffer {
	b := bufferPools[class].Get().(*Buffer)
	b.n = 0
	return b
}

// CopyBuffer returns a buffer holding a copy of packet.
func CopyBuffer(packet []byte) *Buffer {
	b := GetBuffer(len(packet))
	b.n = copy(b.data[Headroom:], packet)
	return b
}

// Bytes returns the whole buffer: headroom, packet, and the space after it.
func (b *Buffer) Bytes() []byte { return b.data }

// Packet returns the packet, which can be edited in place.
func (b *Buffer) Packet() []byte { return b.data[Headroom : Headroom+b.n] }

// MaxPacketSize is the largest packet the buffer holds with Tailroom after it.
func (b *Buffer) MaxPacketSize() int { return len(b.data) - Headroom - Tailroom }

// SetLen sets the packet length after writing at Bytes()[Headroom:].
func (b *Buffer) SetLen(n int) {
	if n < 0 || Headroom+n > len(b.data) {
		panic(fmt.Sprintf("polyamide: packet length %d does not fit a %d-byte buffer", n, len(b.data)))
	}
	b.n = n
}

// Large reports whether the buffer is from the large size class.
func (b *Buffer) Large() bool { return b.class == classLarge }

// Release returns the buffer to its pool. A nil or zero Buffer is ignored.
func (b *Buffer) Release() {
	if b != nil && b.data != nil {
		bufferPools[b.class].Put(b)
	}
}
