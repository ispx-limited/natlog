package event

import (
	"encoding/json"
	"time"
)

// JSON is the wire shape of an event on the webhook and stdout outputs and
// in API answers. Field names are the store's column names, so a reader
// sees one vocabulary everywhere.
type JSON struct {
	Time            string `json:"time"`
	Host            string `json:"host"`
	Vendor          string `json:"vendor"`
	Kind            string `json:"kind"`
	Action          string `json:"action"`
	VRF             string `json:"vrf,omitempty"`
	Protocol        uint8  `json:"protocol"`
	Subscriber      string `json:"subscriber"`
	SubscriberPort  uint16 `json:"subscriber_port,omitempty"`
	External        string `json:"external"`
	ExternalPort    uint16 `json:"external_port,omitempty"`
	ExternalPortEnd uint16 `json:"external_port_end,omitempty"`
	Dest            string `json:"dest,omitempty"`
	DestPort        uint16 `json:"dest_port,omitempty"`
	Username        string `json:"username,omitempty"`
	SessionID       string `json:"session_id,omitempty"`
	NAS             string `json:"nas,omitempty"`
}

// ToJSON converts an event to its wire shape.
func (e *Event) ToJSON() JSON {
	j := JSON{
		Time: e.Time.UTC().Format(time.RFC3339Nano), Host: e.Host, Vendor: e.Vendor,
		Kind: e.Kind.String(), Action: e.Action.String(), VRF: e.VRF, Protocol: e.Protocol,
		Subscriber: e.Subscriber.String(), SubscriberPort: e.SubscriberPort,
		External: e.External.String(), ExternalPort: e.ExternalPort, ExternalPortEnd: e.ExternalPortEnd,
		DestPort: e.DestPort, Username: e.Username, SessionID: e.SessionID, NAS: e.NAS,
	}
	if e.Dest.IsValid() {
		j.Dest = e.Dest.String()
	}
	return j
}

// MarshalJSON writes the wire shape.
func (e Event) MarshalJSON() ([]byte, error) {
	return json.Marshal(e.ToJSON())
}
