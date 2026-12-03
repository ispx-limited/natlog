package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/ispx-limited/natlog/internal/clickhouse"
	"github.com/ispx-limited/natlog/internal/event"
)

// row is an event as ClickHouse returns it in JSONEachRow.
type row struct {
	Time            string `json:"time"`
	Host            string `json:"host"`
	Vendor          string `json:"vendor"`
	Kind            string `json:"kind"`
	Action          string `json:"action"`
	VRF             string `json:"vrf"`
	Protocol        uint8  `json:"protocol"`
	Subscriber      string `json:"subscriber"`
	SubscriberPort  uint16 `json:"subscriber_port"`
	External        string `json:"external"`
	ExternalPort    uint16 `json:"external_port"`
	ExternalPortEnd uint16 `json:"external_port_end"`
	Dest            string `json:"dest"`
	DestPort        uint16 `json:"dest_port"`
	Username        string `json:"username"`
	SessionID       string `json:"session_id"`
	NAS             string `json:"nas"`
}

func (r *row) time() time.Time {
	t, err := time.Parse("2006-01-02 15:04:05.000", r.Time)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

func (r *row) toJSON() event.JSON {
	j := event.JSON{
		Time: r.time().Format(time.RFC3339Nano), Host: r.Host, Vendor: r.Vendor, Kind: r.Kind, Action: r.Action,
		VRF: r.VRF, Protocol: r.Protocol, Subscriber: unmap(r.Subscriber), SubscriberPort: r.SubscriberPort,
		External: r.External, ExternalPort: r.ExternalPort, ExternalPortEnd: r.ExternalPortEnd,
		DestPort: r.DestPort, Username: r.Username, SessionID: r.SessionID, NAS: r.NAS,
	}
	if r.Dest != "0.0.0.0" {
		j.Dest = r.Dest
	}
	return j
}

// unmap turns the ::ffff:a.b.c.d form an IPv6 column returns into a.b.c.d.
func unmap(s string) string {
	a, err := parseAddr(s)
	if err != nil {
		return s
	}
	return a.String()
}

const selectColumns = `SELECT time, host, vendor, kind, action, vrf, protocol, subscriber, subscriber_port, external, external_port, external_port_end, dest, dest_port, username, session_id, nas FROM `

// Holder is a subscriber that held the asked mapping at the asked time.
type Holder struct {
	Subscriber      string `json:"subscriber"`
	Username        string `json:"username,omitempty"`
	Kind            string `json:"kind"`
	Host            string `json:"host"`
	VRF             string `json:"vrf,omitempty"`
	Protocol        uint8  `json:"protocol"`
	SubscriberPort  uint16 `json:"subscriber_port,omitempty"`
	ExternalPort    uint16 `json:"external_port,omitempty"`
	ExternalPortEnd uint16 `json:"external_port_end,omitempty"`
	Dest            string `json:"dest,omitempty"`
	DestPort        uint16 `json:"dest_port,omitempty"`
	// Since is the create that opened the mapping; Until the delete that
	// closed it, empty when none was seen within the lookahead.
	Since string `json:"since"`
	Until string `json:"until,omitempty"`
}

type externalAnswer struct {
	Query   map[string]string `json:"query"`
	Holders []Holder          `json:"holders"`
	Events  []event.JSON      `json:"events"`
	// Truncated says the row limit was hit, so holders may be incomplete.
	Truncated bool `json:"truncated"`
}

// lookupExternal answers "who held external ip (and port) at time at".
//
// Events are read from at-lookback to at+lookahead for the address and
// port (or, for port blocks, for blocks covering the port), then replayed
// in time order: a create or update opens a mapping, a delete closes it. A
// mapping open at the asked time is a holder. Reading beyond the asked
// time is what gives each holder its until.
func (s *Server) lookupExternal(ctx context.Context, _ string, r *http.Request) (any, int, error) {
	q := r.URL.Query()
	ip, err := parseAddr(q.Get("ip"))
	if err != nil || !ip.Is4() {
		return nil, http.StatusBadRequest, fmt.Errorf("ip: an IPv4 address is required")
	}
	at, err := parseTime(q.Get("at"))
	if err != nil {
		return nil, http.StatusBadRequest, fmt.Errorf("at: %w", err)
	}
	lookback, err := parseDuration(q.Get("lookback"), s.Lookback)
	if err != nil {
		return nil, http.StatusBadRequest, fmt.Errorf("lookback: %w", err)
	}
	lookahead, err := parseDuration(q.Get("lookahead"), s.Lookahead)
	if err != nil {
		return nil, http.StatusBadRequest, fmt.Errorf("lookahead: %w", err)
	}
	var port int64 = -1
	if p := q.Get("port"); p != "" {
		port, err = strconv.ParseInt(p, 10, 32)
		if err != nil || port < 0 || port > 65535 {
			return nil, http.StatusBadRequest, fmt.Errorf("port: must be 0 to 65535")
		}
	}

	params := map[string]string{
		"ip": ip.String(), "from": chTime(at.Add(-lookback)), "to": chTime(at.Add(lookahead)),
		"limit": strconv.Itoa(s.MaxRows + 1),
	}
	query := selectColumns + s.Store.Database() + "." + clickhouse.EventsTable +
		" WHERE external = {ip:IPv4} AND time >= {from:DateTime64(3)} AND time <= {to:DateTime64(3)}"
	if port >= 0 {
		params["port"] = strconv.FormatInt(port, 10)
		query += " AND ((kind != 'port_block' AND external_port = {port:UInt16}) OR (kind = 'port_block' AND external_port <= {port:UInt16} AND external_port_end >= {port:UInt16}))"
	}
	query += " ORDER BY time, action LIMIT {limit:UInt32}"

	rows, err := s.query(ctx, query, params)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	ans := externalAnswer{Query: map[string]string{"ip": ip.String(), "at": at.Format(time.RFC3339Nano), "lookback": lookback.String(), "lookahead": lookahead.String()}}
	if port >= 0 {
		ans.Query["port"] = strconv.FormatInt(port, 10)
	}
	if len(rows) > s.MaxRows {
		rows = rows[:s.MaxRows]
		ans.Truncated = true
	}
	ans.Holders = holders(rows, at)
	ans.Events = make([]event.JSON, 0, len(rows))
	for i := range rows {
		ans.Events = append(ans.Events, rows[i].toJSON())
	}
	return ans, len(rows), nil
}

// mappingKey identifies one mapping across its create, update and delete.
type mappingKey struct {
	kind, subscriber, host, vrf     string
	protocol                        uint8
	subscriberPort, extPort, extEnd uint16
	dest                            string
	destPort                        uint16
}

func keyOf(r *row) mappingKey {
	k := mappingKey{kind: r.Kind, subscriber: r.Subscriber, host: r.Host, vrf: r.VRF, protocol: r.Protocol,
		subscriberPort: r.SubscriberPort, extPort: r.ExternalPort, extEnd: r.ExternalPortEnd}
	if r.Kind == "session" {
		k.dest, k.destPort = r.Dest, r.DestPort
	}
	return k
}

// holders replays rows (sorted by time) and returns the mappings open at
// the asked time.
func holders(rows []row, at time.Time) []Holder {
	type state struct {
		since time.Time
		until time.Time
		row   *row
	}
	open := map[mappingKey]*state{}
	var order []mappingKey
	for i := range rows {
		r := &rows[i]
		t := r.time()
		k := keyOf(r)
		switch r.Action {
		case "create", "update":
			if t.After(at) {
				continue
			}
			if st, ok := open[k]; ok {
				st.row = r
				continue
			}
			open[k] = &state{since: t, row: r}
			order = append(order, k)
		case "delete":
			st, ok := open[k]
			if !ok {
				continue
			}
			if t.After(at) {
				if st.until.IsZero() {
					st.until = t
				}
				continue
			}
			delete(open, k)
		}
	}
	out := make([]Holder, 0, len(open))
	for _, k := range order {
		st, ok := open[k]
		if !ok {
			continue
		}
		r := st.row
		h := Holder{
			Subscriber: unmap(r.Subscriber), Username: r.Username, Kind: r.Kind, Host: r.Host, VRF: r.VRF, Protocol: r.Protocol,
			SubscriberPort: r.SubscriberPort, ExternalPort: r.ExternalPort, ExternalPortEnd: r.ExternalPortEnd,
			DestPort: r.DestPort, Since: st.since.Format(time.RFC3339Nano),
		}
		if r.Kind == "session" {
			h.Dest = r.Dest
		}
		if !st.until.IsZero() {
			h.Until = st.until.Format(time.RFC3339Nano)
		}
		out = append(out, h)
	}
	return out
}

type subscriberAnswer struct {
	Query     map[string]string `json:"query"`
	Events    []event.JSON      `json:"events"`
	Truncated bool              `json:"truncated"`
}

// lookupSubscriber lists what a subscriber address held between from and to.
func (s *Server) lookupSubscriber(ctx context.Context, _ string, r *http.Request) (any, int, error) {
	q := r.URL.Query()
	ip, err := parseAddr(q.Get("ip"))
	if err != nil {
		return nil, http.StatusBadRequest, fmt.Errorf("ip: %w", err)
	}
	from, err := parseTime(q.Get("from"))
	if err != nil {
		return nil, http.StatusBadRequest, fmt.Errorf("from: %w", err)
	}
	to, err := parseTime(q.Get("to"))
	if err != nil {
		return nil, http.StatusBadRequest, fmt.Errorf("to: %w", err)
	}
	if to.Before(from) {
		return nil, http.StatusBadRequest, fmt.Errorf("to is before from")
	}
	params := map[string]string{"ip": ip.String(), "from": chTime(from), "to": chTime(to), "limit": strconv.Itoa(s.MaxRows + 1)}
	query := selectColumns + s.Store.Database() + "." + clickhouse.EventsTable +
		" WHERE subscriber = toIPv6({ip:String}) AND time >= {from:DateTime64(3)} AND time <= {to:DateTime64(3)} ORDER BY time LIMIT {limit:UInt32}"
	rows, err := s.query(ctx, query, params)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	ans := subscriberAnswer{Query: map[string]string{"ip": ip.String(), "from": from.Format(time.RFC3339Nano), "to": to.Format(time.RFC3339Nano)}}
	if len(rows) > s.MaxRows {
		rows = rows[:s.MaxRows]
		ans.Truncated = true
	}
	ans.Events = make([]event.JSON, 0, len(rows))
	for i := range rows {
		ans.Events = append(ans.Events, rows[i].toJSON())
	}
	return ans, len(rows), nil
}

func (s *Server) query(ctx context.Context, query string, params map[string]string) ([]row, error) {
	var rows []row
	err := s.Store.Query(ctx, query, params, func(raw json.RawMessage) error {
		var r row
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		rows = append(rows, r)
		return nil
	})
	return rows, err
}
