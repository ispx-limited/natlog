package syslog

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"
)

var now = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)

func TestParse(t *testing.T) {
	cases := []struct {
		in                  string
		host, program, text string
		time                time.Time
	}{
		{
			in:   "<134>Jun 14 12:17:35 dut-vm fp-cgnat[2484]: NEW CONN: fwd proto 6 10.100.0.1:4241 -> 10.200.0.1:33815",
			host: "dut-vm", program: "fp-cgnat", text: "NEW CONN: fwd proto 6 10.100.0.1:4241 -> 10.200.0.1:33815",
			time: time.Date(2025, 6, 14, 12, 17, 35, 0, time.UTC),
		},
		{
			in:   "<14>Mar  9 08:02:46 cgn1 A VRF 0 INT 100.64.10.22 EXT 203.0.113.18:1024-2047",
			host: "cgn1", text: "A VRF 0 INT 100.64.10.22 EXT 203.0.113.18:1024-2047",
			time: time.Date(2026, 3, 9, 8, 2, 46, 0, time.UTC),
		},
		{
			in:   "<165>1 2026-03-10T11:59:00.123Z cgn2 nat 1234 ID47 - LSN_ADD 100.64.5.10%0:40000 6 203.0.113.50%0:1024 198.51.100.1 80",
			host: "cgn2", program: "nat", text: "LSN_ADD 100.64.5.10%0:40000 6 203.0.113.50%0:1024 198.51.100.1 80",
			time: time.Date(2026, 3, 10, 11, 59, 0, 123000000, time.UTC),
		},
		{
			in:   `<165>1 2026-03-10T11:59:00Z cgn2 - - - [x@1 a="b]c"] hello`,
			host: "cgn2", text: "hello",
			time: time.Date(2026, 3, 10, 11, 59, 0, 0, time.UTC),
		},
		{
			in:   "<190>Oct 18 10:23:27 mx1 (FPC Slot 1, PIC Slot 0) {ms10}[FWNAT]: ASP_NAT_PORT_BLOCK_ALLOC: 10.1.1.1 -> 192.0.2.1:1024-1535 0x5a5cbfd4",
			host: "mx1", text: "(FPC Slot 1, PIC Slot 0) {ms10}[FWNAT]: ASP_NAT_PORT_BLOCK_ALLOC: 10.1.1.1 -> 192.0.2.1:1024-1535 0x5a5cbfd4",
			time: time.Date(2025, 10, 18, 10, 23, 27, 0, time.UTC),
		},
		{
			in:   "A VRF 0 6 INT 100.64.10.20:57938 EXT 203.0.113.17:28475 DST 198.51.100.206:443 DIR OUT",
			text: "A VRF 0 6 INT 100.64.10.20:57938 EXT 203.0.113.17:28475 DST 198.51.100.206:443 DIR OUT",
			time: now,
		},
		{
			in:   "<13>Mar 10 11:00:00 cgn3/vrf1 CEF:0|A10|CFW|6.0.0-P1|CGN 100|Nat Port Allocated|5|proto=TCP src=1.2.3.4",
			host: "cgn3/vrf1", program: "CEF", text: "0|A10|CFW|6.0.0-P1|CGN 100|Nat Port Allocated|5|proto=TCP src=1.2.3.4",
			time: time.Date(2026, 3, 10, 11, 0, 0, 0, time.UTC),
		},
	}
	for _, c := range cases {
		m := Parse(c.in, now)
		if m.Host != c.host || m.Program != c.program || m.Text != c.text || !m.Time.Equal(c.time) {
			t.Errorf("Parse(%q)\n got host=%q program=%q text=%q time=%v\nwant host=%q program=%q text=%q time=%v",
				c.in, m.Host, m.Program, m.Text, m.Time, c.host, c.program, c.text, c.time)
		}
	}
}

func TestParse3164YearRollover(t *testing.T) {
	jan1 := time.Date(2027, 1, 1, 0, 0, 10, 0, time.UTC)
	m := Parse("<14>Dec 31 23:59:58 cgn1 x: y", jan1)
	if m.Time.Year() != 2026 {
		t.Errorf("stamp from last year read as %v", m.Time)
	}
}

func TestServerUDPAndTCP(t *testing.T) {
	var mu sync.Mutex
	var got []Message
	s := &Server{
		Addr: "127.0.0.1:0", UDP: true, TCP: true,
		Handler: func(m Message) {
			mu.Lock()
			got = append(got, m)
			mu.Unlock()
		},
		Now: func() time.Time { return now },
	}
	// Bind to fixed ports so UDP and TCP share one address, as in production.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	s.Addr = addr

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	waitFor(t, func() bool {
		c, err := net.Dial("tcp", addr)
		if err == nil {
			_ = c.Close()
		}
		return err == nil
	})

	u, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Write([]byte("<14>Mar 10 11:00:00 cgn1 A VRF 0 INT 100.64.0.1 EXT 203.0.113.1")); err != nil {
		t.Fatal(err)
	}
	_ = u.Close()

	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	// Newline-delimited, then octet-counted, then a raw line with no header.
	frame := "<14>Mar 10 11:00:01 cgn1 D VRF 0 INT 100.64.0.1 EXT 203.0.113.1"
	if _, err := c.Write([]byte("<14>Mar 10 11:00:00 cgn1 hello: one\r\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte(itoa(len(frame)) + " " + frame)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("raw line\n")); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()

	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 4 })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	texts := map[string]bool{}
	for _, m := range got {
		texts[m.Text] = true
		if m.Host == "" {
			t.Errorf("message without host: %+v", m)
		}
	}
	for _, want := range []string{"A VRF 0 INT 100.64.0.1 EXT 203.0.113.1", "one", "D VRF 0 INT 100.64.0.1 EXT 203.0.113.1", "raw line"} {
		if !texts[want] {
			t.Errorf("missing %q in %v", want, texts)
		}
	}
}

func itoa(n int) string {
	return fmt.Sprint(n)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}
