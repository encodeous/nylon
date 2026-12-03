package polyamide

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGetBufferPicksSmallestClass(t *testing.T) {
	for _, c := range []struct {
		size int
		want int
	}{
		{0, SmallBufferSize},
		{1500, SmallBufferSize},
		{SmallBufferSize - Headroom - Tailroom, SmallBufferSize},
		{SmallBufferSize - Headroom - Tailroom + 1, MediumBufferSize},
		{9000, MediumBufferSize},
		{9001 + MediumBufferSize, LargeBufferSize},
		{LargeBufferSize - Headroom - Tailroom, LargeBufferSize},
	} {
		b := GetBuffer(c.size)
		require.Len(t, b.Bytes(), c.want, "size %d", c.size)
		require.GreaterOrEqual(t, b.MaxPacketSize(), c.size)
		require.Empty(t, b.Packet())
		b.Release()
	}
	require.Panics(t, func() { GetBuffer(LargeBufferSize) })
	require.True(t, GetLargeBuffer().Large())
	require.False(t, GetBuffer(1).Large())
}

func TestBufferPacketView(t *testing.T) {
	b := CopyBuffer([]byte{1, 2, 3})
	require.Equal(t, []byte{1, 2, 3}, b.Packet())
	require.Equal(t, []byte{1, 2, 3}, b.Bytes()[Headroom:Headroom+3])
	b.Packet()[0] = 9
	b.SetLen(2)
	require.Equal(t, []byte{9, 2}, b.Packet())
	require.Panics(t, func() { b.SetLen(len(b.Bytes())) })
	b.Release()
	// A reused buffer starts empty.
	require.Empty(t, GetBuffer(3).Packet())
	var none *Buffer
	none.Release()
	new(Buffer).Release() // a zero Buffer does not enter the pool
	require.Len(t, GetBuffer(1).Bytes(), SmallBufferSize)
}
