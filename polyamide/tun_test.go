package polyamide

import (
	"encoding/binary"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
)

// testTUN serves queued reads and records writes. Like the Linux TUN, Write
// reports bytes written.
type testTUN struct {
	reads  [][][]byte // each read returns these packets
	err    error      // returned with the last read
	writes [][]byte
	caps   []int // capacity after the offset of each written buffer
	batch  int
	mtu    int
	mtuErr error
	gro    bool
	udpGRO bool
	errs   []error // returned with each read, before err
}

func (h *testTUN) Read(bufs [][]byte, sizes []int, offset int) (int, error) {
	if len(h.reads) == 0 {
		return 0, io.EOF
	}
	read := h.reads[0]
	h.reads = h.reads[1:]
	for i, p := range read {
		sizes[i] = copy(bufs[i][offset:], p) // truncates, like wintun
	}
	if len(h.errs) > 0 {
		err := h.errs[0]
		h.errs = h.errs[1:]
		if err != nil {
			return len(read), err
		}
	}
	if len(h.reads) == 0 {
		return len(read), h.err
	}
	return len(read), nil
}

func (h *testTUN) Write(bufs [][]byte, offset int) (int, error) {
	total := 0
	for _, b := range bufs {
		h.writes = append(h.writes, append([]byte(nil), b[offset:]...))
		h.caps = append(h.caps, cap(b)-offset)
		total += len(b) - offset
	}
	return total, nil
}
func (h *testTUN) MTU() (int, error)   { return h.mtu, h.mtuErr }
func (*testTUN) Name() (string, error) { return "test-tun", nil }
func (h *testTUN) BatchSize() int      { return h.batch }
func (*testTUN) Close() error          { return nil }
func (h *testTUN) GRO() bool           { return h.gro }
func (h *testTUN) UDPGRO() bool        { return h.udpGRO }

func ipv4(size int) []byte {
	p := make([]byte, size)
	p[0] = 0x45
	binary.BigEndian.PutUint16(p[2:4], uint16(size))
	p[8] = 64
	return p
}

// tcp4 returns a TCP packet of one flow, identified by its source port.
func tcp4(size int, sport uint16) []byte {
	p := ipv4(size)
	p[9] = 6
	copy(p[12:20], []byte{10, 0, 0, 1, 10, 0, 0, 2})
	binary.BigEndian.PutUint16(p[20:22], sport)
	binary.BigEndian.PutUint16(p[22:24], 443)
	p[32] = 5 << 4 // 20-byte TCP header
	return p
}

func TestT2MReaderHandsOffBuffers(t *testing.T) {
	valid, padded := ipv4(40), append(ipv4(28), 0, 0, 0)
	dev := &testTUN{batch: 4, mtu: 1420, reads: [][][]byte{{valid, {0xff}, {}, padded}, {valid}}, err: io.ErrUnexpectedEOF}
	r, err := NewT2MReader(dev)
	require.NoError(t, err)
	first, err := r.Read()
	require.NoError(t, err)
	require.Len(t, first, 2)
	require.Equal(t, valid, first[0].Bytes())
	require.Equal(t, padded[:28], first[1].Bytes(), "padding is trimmed")
	require.Nil(t, first[0].From)
	require.Len(t, first[0].Buffer.Bytes(), SmallBufferSize, "MTU 1420 reads into small buffers")
	owned := first[0].Buffer
	// Packets read with an error are still returned, in fresh buffers.
	second, err := r.Read()
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.Len(t, second, 1)
	require.NotSame(t, owned, second[0].Buffer)
	require.Equal(t, valid, owned.Packet(), "a handed-off buffer is not reused")
	owned.Release()
	second[0].Buffer.Release()
	first[1].Buffer.Release()
	_, err = NewT2MReader(&testTUN{})
	require.ErrorIs(t, err, ErrInvalidTUNRead)
}

func TestT2MReaderFollowsMTU(t *testing.T) {
	dev := &testTUN{batch: 1, mtu: 1500, reads: [][][]byte{{ipv4(40)}, {ipv4(40)}, {ipv4(40)}}}
	r, err := NewT2MReader(dev)
	require.NoError(t, err)
	read := func() *Buffer {
		packets, err := r.Read()
		require.NoError(t, err)
		require.Len(t, packets, 1)
		return packets[0].Buffer
	}
	require.Len(t, read().Bytes(), SmallBufferSize)
	r.SetMTU(9000)
	require.Len(t, read().Bytes(), MediumBufferSize)
	r.SetMTU(1500)
	require.Len(t, read().Bytes(), SmallBufferSize)
}

func TestM2TBatchWritesInPlace(t *testing.T) {
	dev := new(testTUN)
	var batch M2TBatch
	require.NoError(t, batch.Write(dev))
	require.Nil(t, dev.writes, "an empty batch does not write")
	packet := ipv4(40)
	batch.Add(CopyBuffer(packet))
	batch.Add(CopyBuffer(packet))
	require.NoError(t, batch.Write(dev))
	require.Equal(t, [][]byte{packet, packet}, dev.writes)
	require.NoError(t, batch.Write(dev), "Write empties the batch")
	require.Len(t, dev.writes, 2)
}

func TestM2TBatchPromotesGROHeads(t *testing.T) {
	write := func(gro bool) []int {
		dev := &testTUN{gro: gro}
		var batch M2TBatch
		for _, p := range [][]byte{tcp4(1400, 1), tcp4(1400, 2), tcp4(1400, 1), ipv4(40), tcp4(1400, 1)} {
			batch.Add(CopyBuffer(p))
		}
		require.NoError(t, batch.Write(dev))
		require.Equal(t, tcp4(1400, 1), dev.writes[0], "promotion keeps the packet")
		return dev.caps
	}
	small, large := SmallBufferSize-Headroom, LargeBufferSize-Headroom
	// Only the first packet of the flow with several packets gets room to coalesce.
	require.Equal(t, []int{large, small, small, small, small}, write(true))
	require.Equal(t, []int{small, small, small, small, small}, write(false))
}

// udp4 returns a UDP packet of one flow, identified by its source port.
func udp4(size int, sport uint16) []byte {
	p := tcp4(size, sport)
	p[9] = 17
	return p
}

func TestM2TBatchPromotesOnlyCoalescableFlows(t *testing.T) {
	ack := tcp4(40, 3) // no payload
	options := tcp4(1400, 4)
	options[0] = 0x46 // a 24-byte IPv4 header
	write := func(udpGRO bool) []int {
		dev := &testTUN{gro: true, udpGRO: udpGRO}
		var batch M2TBatch
		for _, p := range [][]byte{ack, ack, options, options, udp4(1400, 5), udp4(1400, 5)} {
			batch.Add(CopyBuffer(p))
		}
		require.NoError(t, batch.Write(dev))
		return dev.caps
	}
	small, large := SmallBufferSize-Headroom, LargeBufferSize-Headroom
	require.Equal(t, []int{small, small, small, small, small, small}, write(false))
	require.Equal(t, []int{small, small, small, small, large, small}, write(true))
}

type tooSmall int

func (e tooSmall) Error() string         { return "too small" }
func (e tooSmall) NeededBufferSize() int { return int(e) }

func TestT2MReaderGrowsAfterDroppedPacket(t *testing.T) {
	dev := &testTUN{batch: 2, mtu: 1420, reads: [][][]byte{{ipv4(40)}, {ipv4(40)}}, errs: []error{tooSmall(8000)}}
	r, err := NewT2MReader(dev)
	require.NoError(t, err)
	packets, err := r.Read()
	require.NoError(t, err, "a dropped packet is not fatal")
	require.Len(t, packets, 1, "packets read before the drop are kept")
	packets[0].Buffer.Release()
	packets, err = r.Read()
	require.NoError(t, err)
	require.Len(t, packets[0].Buffer.Bytes(), MediumBufferSize, "later reads fit the dropped packet")
}

func TestT2MReaderGrowsAfterTruncatedPacket(t *testing.T) {
	dev := &testTUN{batch: 1, mtu: 1420, reads: [][][]byte{{ipv4(9000)}, {ipv4(9000)}}}
	r, err := NewT2MReader(dev)
	require.NoError(t, err)
	packets, err := r.Read()
	require.NoError(t, err)
	require.Empty(t, packets, "a truncated packet is dropped")
	packets, err = r.Read()
	require.NoError(t, err)
	require.Len(t, packets, 1)
	require.Equal(t, ipv4(9000), packets[0].Bytes())
}

func TestT2MReaderClampsMTU(t *testing.T) {
	for _, dev := range []*testTUN{{batch: 1, mtu: 65535}, {batch: 1, mtuErr: io.EOF}} {
		dev.reads = [][][]byte{{ipv4(40)}}
		r, err := NewT2MReader(dev)
		require.NoError(t, err)
		packets, err := r.Read()
		require.NoError(t, err)
		require.Len(t, packets[0].Buffer.Bytes(), LargeBufferSize)
	}
	r, err := NewT2MReader(&testTUN{batch: 1, mtu: 1420, reads: [][][]byte{{ipv4(40)}}})
	require.NoError(t, err)
	r.SetMTU(65535)
	_, err = r.Read()
	require.NoError(t, err)
}
