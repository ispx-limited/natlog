package clickhouse

import (
	"bytes"
	"net/netip"
	"testing"
	"time"
)

func TestRowBinaryEncoding(t *testing.T) {
	var r RowBinary
	r.UInt8(7)
	r.UInt16(0x0102)
	r.UInt32(0x01020304)
	r.Int64(-1)
	r.String("ab")
	r.String("")
	r.IPv4(netip.MustParseAddr("1.2.3.4"))
	r.IPv4(netip.MustParseAddr("::ffff:1.2.3.4"))
	r.IPv4(netip.MustParseAddr("2001:db8::1"))
	r.IPv6(netip.MustParseAddr("2001:db8::1"))
	r.IPv6(netip.MustParseAddr("1.2.3.4"))
	r.IPv6(netip.Addr{})
	r.DateTime64Milli(time.UnixMilli(0x0102030405))
	r.EndRow()
	want := []byte{
		7,
		0x02, 0x01,
		0x04, 0x03, 0x02, 0x01,
		0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff,
		2, 'a', 'b',
		0,
		0x04, 0x03, 0x02, 0x01,
		0x04, 0x03, 0x02, 0x01,
		0, 0, 0, 0,
		0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1,
		0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff, 1, 2, 3, 4,
		0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0,
		0x05, 0x04, 0x03, 0x02, 0x01, 0, 0, 0,
	}
	if !bytes.Equal(r.Bytes(), want) {
		t.Errorf("encoding differs\n got % x\nwant % x", r.Bytes(), want)
	}
	if r.Rows() != 1 {
		t.Errorf("rows = %d", r.Rows())
	}
	r.Reset()
	if r.Len() != 0 || r.Rows() != 0 {
		t.Error("Reset did not empty the body")
	}
}

func TestLongStringLength(t *testing.T) {
	var r RowBinary
	s := string(make([]byte, 300))
	r.String(s)
	// 300 = 0xAC 0x02 in LEB128.
	if r.buf[0] != 0xac || r.buf[1] != 0x02 || len(r.buf) != 302 {
		t.Errorf("bad varint length prefix: % x", r.buf[:2])
	}
}

func TestDDLMentionsRetention(t *testing.T) {
	ddl := DDL("natlog", 90, 730)
	for _, want := range []string{"toIntervalDay(90)", "toIntervalDay(730)", "ORDER BY (external, external_port, time)", "PROJECTION by_subscriber"} {
		if !bytes.Contains([]byte(ddl), []byte(want)) {
			t.Errorf("DDL lacks %q", want)
		}
	}
}
