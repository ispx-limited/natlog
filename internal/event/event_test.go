package event

import (
	"net/netip"
	"testing"
	"time"
)

func TestParseProtocol(t *testing.T) {
	cases := map[string]uint8{"6": 6, "17": 17, "TCP": 6, "udp": 17, "Icmp": 1, "255": 255}
	for in, want := range cases {
		got, err := ParseProtocol(in)
		if err != nil || got != want {
			t.Errorf("ParseProtocol(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "256", "tcpx", "-1"} {
		if _, err := ParseProtocol(bad); err == nil {
			t.Errorf("ParseProtocol(%q) accepted", bad)
		}
	}
}

func TestValidate(t *testing.T) {
	ok := Event{
		Time: time.Now(), Kind: KindSession, Action: ActionCreate,
		Subscriber: netip.MustParseAddr("10.0.0.1"), External: netip.MustParseAddr("203.0.113.1"),
		Dest: netip.MustParseAddr("198.51.100.1"),
	}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid session rejected: %v", err)
	}
	noDest := ok
	noDest.Dest = netip.Addr{}
	if err := noDest.Validate(); err == nil {
		t.Error("session without destination accepted")
	}
	block := ok
	block.Kind, block.Dest = KindPortBlock, netip.Addr{}
	block.ExternalPort, block.ExternalPortEnd = 2048, 1024
	if err := block.Validate(); err == nil {
		t.Error("inverted port block accepted")
	}
}

func TestKindAndActionRoundTrip(t *testing.T) {
	for _, k := range []Kind{KindSession, KindPort, KindPortBlock, KindAddress} {
		got, err := ParseKind(k.String())
		if err != nil || got != k {
			t.Errorf("kind %v did not round-trip: %v %v", k, got, err)
		}
	}
	for _, a := range []Action{ActionCreate, ActionDelete, ActionUpdate} {
		got, err := ParseAction(a.String())
		if err != nil || got != a {
			t.Errorf("action %v did not round-trip: %v %v", a, got, err)
		}
	}
	if _, err := ParseKind("unknown"); err == nil {
		t.Error("ParseKind accepted unknown")
	}
}
