// Package event defines the normalised translation event every input
// produces and every output consumes. A CGNAT device reports a handful of
// things in whatever words its vendor chose: a session was created or
// torn down, a port or a block of ports was assigned to a subscriber, a
// subscriber was given a whole public address. This package names those
// things once, so a vendor grammar maps into it and nothing downstream
// knows the vendor.
package event

import (
	"fmt"
	"net/netip"
	"strings"
	"time"
)

// Kind is what the device is telling us about.
type Kind uint8

// The event kinds, in the order their numeric values are stored.
const (
	KindUnknown Kind = iota
	// KindSession is a full five-tuple translation: subscriber address and
	// port, translated address and port, destination address and port.
	KindSession
	// KindPort is a subscriber address and port mapped to a translated
	// address and port, with no destination. Endpoint-independent mapping
	// logs look like this.
	KindPort
	// KindPortBlock is a range of translated ports given to a subscriber
	// address, the port block allocation that makes CGNAT logging tractable.
	KindPortBlock
	// KindAddress is a whole translated address given to a subscriber
	// address, as in 1:1 NAT or deterministic pools.
	KindAddress
)

var kindNames = [...]string{"unknown", "session", "port", "port_block", "address"}

func (k Kind) String() string {
	if int(k) < len(kindNames) {
		return kindNames[k]
	}
	return fmt.Sprintf("kind(%d)", uint8(k))
}

// ParseKind reads a kind as written in a grammar.
func ParseKind(s string) (Kind, error) {
	for i, n := range kindNames {
		if n == s && i != 0 {
			return Kind(i), nil
		}
	}
	return KindUnknown, fmt.Errorf("unknown event kind %q (session, port, port_block or address)", s)
}

// Action is what happened to the mapping.
type Action uint8

// The actions, in the order their numeric values are stored.
const (
	ActionUnknown Action = iota
	ActionCreate
	ActionDelete
	// ActionUpdate is a device re-announcing a mapping it still holds, as
	// Juniper's PBA interim log and A10's periodic refresh do.
	ActionUpdate
)

var actionNames = [...]string{"unknown", "create", "delete", "update"}

func (a Action) String() string {
	if int(a) < len(actionNames) {
		return actionNames[a]
	}
	return fmt.Sprintf("action(%d)", uint8(a))
}

// ParseAction reads an action as written in a grammar or a value map.
func ParseAction(s string) (Action, error) {
	for i, n := range actionNames {
		if n == s && i != 0 {
			return Action(i), nil
		}
	}
	return ActionUnknown, fmt.Errorf("unknown action %q (create, delete or update)", s)
}

// Event is one normalised translation event.
//
// Subscriber is the address on the inside of the NAT. It is a full netip.Addr
// rather than a 4-byte value because DS-Lite logs the B4's IPv6 address and
// MAP deployments log the CE, and the question "which subscriber" has the
// same shape either way. External and Dest are the translated and remote
// addresses, IPv4 in every CGNAT deployment seen so far; they are carried
// as netip.Addr for uniformity, and the store keeps them as IPv4.
//
// Port fields are zero when the kind does not carry them. ExternalPortEnd is
// set only for KindPortBlock, where ExternalPort is the first port of the
// block.
type Event struct {
	Time   time.Time
	Host   string
	Vendor string
	Kind   Kind
	Action Action
	VRF    string

	Protocol uint8

	Subscriber     netip.Addr
	SubscriberPort uint16

	External        netip.Addr
	ExternalPort    uint16
	ExternalPortEnd uint16

	Dest     netip.Addr
	DestPort uint16

	// Identity learned from RADIUS accounting, when natlog has it. Empty
	// otherwise; the store keeps the address regardless.
	Username  string
	SessionID string
	NAS       string
}

// Validate reports whether the event carries what its kind requires. A
// grammar that matched but left a required field empty is a grammar bug,
// and the pipeline counts it rather than storing a row that cannot answer a
// lookup.
func (e *Event) Validate() error {
	if e.Time.IsZero() {
		return fmt.Errorf("event has no time")
	}
	if e.Action == ActionUnknown {
		return fmt.Errorf("event has no action")
	}
	if !e.Subscriber.IsValid() {
		return fmt.Errorf("event has no subscriber address")
	}
	if !e.External.IsValid() {
		return fmt.Errorf("event has no external address")
	}
	switch e.Kind {
	case KindSession:
		if !e.Dest.IsValid() {
			return fmt.Errorf("session event has no destination address")
		}
	case KindPortBlock:
		if e.ExternalPortEnd < e.ExternalPort {
			return fmt.Errorf("port block ends (%d) before it starts (%d)", e.ExternalPortEnd, e.ExternalPort)
		}
	case KindPort, KindAddress:
	default:
		return fmt.Errorf("event has no kind")
	}
	return nil
}

// Protocol numbers as IANA assigns them, for grammars that log the name.
var protocolNumbers = map[string]uint8{
	"icmp": 1, "igmp": 2, "tcp": 6, "udp": 17, "gre": 47, "esp": 50, "ah": 51, "icmpv6": 58, "sctp": 132, "udplite": 136,
}

// ParseProtocol accepts an IANA number or a protocol name in any case.
func ParseProtocol(s string) (uint8, error) {
	if n, ok := protocolNumbers[strings.ToLower(s)]; ok {
		return n, nil
	}
	var v uint
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("unknown protocol %q", s)
		}
		v = v*10 + uint(c-'0')
		if v > 255 {
			return 0, fmt.Errorf("protocol number %q out of range", s)
		}
	}
	if s == "" {
		return 0, fmt.Errorf("empty protocol")
	}
	return uint8(v), nil
}
