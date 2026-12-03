package api

import (
	"testing"
	"time"
)

func mk(t string, kind, action, sub string, ext uint16, end uint16) row {
	return row{Time: t, Kind: kind, Action: action, Subscriber: sub, Host: "cgn1", External: "203.0.113.1", ExternalPort: ext, ExternalPortEnd: end, Protocol: 6}
}

func TestHoldersReplay(t *testing.T) {
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	rows := []row{
		// Block held by A across the asked time, released after it.
		mk("2026-01-01 10:00:00.000", "port_block", "create", "::ffff:100.64.0.1", 1024, 1535),
		mk("2026-01-01 11:00:00.000", "port_block", "update", "::ffff:100.64.0.1", 1024, 1535),
		mk("2026-01-01 12:30:00.000", "port_block", "delete", "::ffff:100.64.0.1", 1024, 1535),
		// Port held by B and released before the asked time: not a holder.
		mk("2026-01-01 11:00:00.000", "port", "create", "::ffff:100.64.0.2", 1100, 0),
		mk("2026-01-01 11:30:00.000", "port", "delete", "::ffff:100.64.0.2", 1100, 0),
		// Port taken by C after the asked time: not a holder.
		mk("2026-01-01 12:10:00.000", "port", "create", "::ffff:100.64.0.3", 1100, 0),
		// Delete with no create in the window: ignored.
		mk("2026-01-01 11:50:00.000", "port", "delete", "::ffff:100.64.0.4", 1200, 0),
		// Session still open at the asked time with no delete seen.
		mk("2026-01-01 11:59:00.000", "session", "create", "::ffff:100.64.0.5", 1300, 0),
	}
	hs := holders(rows, at)
	if len(hs) != 2 {
		t.Fatalf("holders = %+v", hs)
	}
	if hs[0].Subscriber != "100.64.0.1" || hs[0].Kind != "port_block" || hs[0].Since != "2026-01-01T10:00:00Z" || hs[0].Until != "2026-01-01T12:30:00Z" {
		t.Errorf("block holder = %+v", hs[0])
	}
	if hs[1].Subscriber != "100.64.0.5" || hs[1].Until != "" {
		t.Errorf("session holder = %+v", hs[1])
	}
}

func TestParseTime(t *testing.T) {
	a, err := parseTime("1767268800")
	if err != nil || !a.Equal(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("unix seconds: %v %v", a, err)
	}
	b, err := parseTime("2026-01-01T13:00:00+01:00")
	if err != nil || !b.Equal(a) {
		t.Errorf("rfc3339 with zone: %v %v", b, err)
	}
	if _, err := parseTime("yesterday"); err == nil {
		t.Error("accepted nonsense")
	}
	if chTime(a) != "2026-01-01 12:00:00.000" {
		t.Errorf("chTime = %q", chTime(a))
	}
}

func TestThrottle(t *testing.T) {
	th := newThrottle(3, time.Minute)
	for i := 0; i < 3; i++ {
		if th.blocked("10.0.0.1") {
			t.Fatal("blocked too early")
		}
		th.fail("10.0.0.1")
	}
	if !th.blocked("10.0.0.1") {
		t.Error("not blocked after the limit")
	}
	if th.blocked("10.0.0.2") {
		t.Error("another address blocked")
	}
}
