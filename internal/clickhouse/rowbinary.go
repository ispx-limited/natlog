package clickhouse

import (
	"encoding/binary"
	"net/netip"
	"time"
)

// RowBinary builds the body of a RowBinary insert: each row is its
// columns in table order, each column in ClickHouse's native little-endian
// encoding with a LEB128 length before a string. It is a byte slice with
// an append method per type, so a batch of a hundred thousand events is one
// allocation that grows.
type RowBinary struct {
	buf  []byte
	rows int
}

// Rows is the number of rows appended.
func (r *RowBinary) Rows() int { return r.rows }

// Bytes is the encoded body.
func (r *RowBinary) Bytes() []byte { return r.buf }

// Len is the body size in bytes.
func (r *RowBinary) Len() int { return len(r.buf) }

// Reset empties the body, keeping the capacity.
func (r *RowBinary) Reset() {
	r.buf = r.buf[:0]
	r.rows = 0
}

// EndRow counts a row. Call it after the last column of each row.
func (r *RowBinary) EndRow() { r.rows++ }

// UInt8 appends a UInt8, Int8 or Enum8 value.
func (r *RowBinary) UInt8(v uint8) { r.buf = append(r.buf, v) }

// UInt16 appends a UInt16.
func (r *RowBinary) UInt16(v uint16) { r.buf = binary.LittleEndian.AppendUint16(r.buf, v) }

// UInt32 appends a UInt32.
func (r *RowBinary) UInt32(v uint32) { r.buf = binary.LittleEndian.AppendUint32(r.buf, v) }

// Int64 appends an Int64.
func (r *RowBinary) Int64(v int64) { r.buf = binary.LittleEndian.AppendUint64(r.buf, uint64(v)) }

// String appends a String or LowCardinality(String).
func (r *RowBinary) String(s string) {
	r.buf = binary.AppendUvarint(r.buf, uint64(len(s)))
	r.buf = append(r.buf, s...)
}

// DateTime64Milli appends a DateTime64(3) value.
func (r *RowBinary) DateTime64Milli(t time.Time) { r.Int64(t.UnixMilli()) }

// IPv4 appends an IPv4 column. ClickHouse stores IPv4 as the address read
// as a big-endian UInt32, written little-endian like every number. An
// address that is not IPv4 is written as 0.0.0.0.
func (r *RowBinary) IPv4(a netip.Addr) {
	a = a.Unmap()
	if !a.Is4() {
		r.UInt32(0)
		return
	}
	b := a.As4()
	r.UInt32(binary.BigEndian.Uint32(b[:]))
}

// IPv6 appends an IPv6 column: sixteen bytes in network order. An IPv4
// address is written in its IPv4-mapped form, which is how ClickHouse
// itself stores one in an IPv6 column.
func (r *RowBinary) IPv6(a netip.Addr) {
	if !a.IsValid() {
		r.buf = append(r.buf, make([]byte, 16)...)
		return
	}
	b := netip.AddrFrom16(a.As16()).As16()
	r.buf = append(r.buf, b[:]...)
}
