package clickhouse

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"testing"
	"time"
)

// TestIntegration runs against a real ClickHouse named by
// NATLOG_TEST_CLICKHOUSE (for example http://127.0.0.1:8123, with
// NATLOG_TEST_CLICKHOUSE_USER and _PASSWORD when needed). It is skipped
// otherwise. CI runs it with a service container.
func TestIntegration(t *testing.T) {
	url := os.Getenv("NATLOG_TEST_CLICKHOUSE")
	if url == "" {
		t.Skip("NATLOG_TEST_CLICKHOUSE not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c, err := New(Config{URL: url, Database: "natlog_test", Username: os.Getenv("NATLOG_TEST_CLICKHOUSE_USER"), Password: os.Getenv("NATLOG_TEST_CLICKHOUSE_PASSWORD")})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ExecDefaultDB(ctx, "DROP DATABASE IF EXISTS natlog_test"); err != nil {
		t.Fatal(err)
	}
	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	// Migrate twice: the second run must be a no-op apart from the TTL
	// change, which is metadata only.
	if err := c.Migrate(ctx, 30, 365); err != nil {
		t.Fatal(err)
	}
	if err := c.Migrate(ctx, 60, 365); err != nil {
		t.Fatal(err)
	}

	var enc RowBinary
	now := time.Now().UTC().Truncate(time.Millisecond)
	enc.DateTime64Milli(now)
	enc.String("cgn1")
	enc.String("nfware")
	enc.UInt8(3) // port_block
	enc.UInt8(1) // create
	enc.String("0")
	enc.UInt8(6)
	enc.IPv6(netip.MustParseAddr("100.64.1.2"))
	enc.UInt16(0)
	enc.IPv4(netip.MustParseAddr("203.0.113.9"))
	enc.UInt16(1024)
	enc.UInt16(1535)
	enc.IPv4(netip.Addr{})
	enc.UInt16(0)
	enc.String("")
	enc.String("")
	enc.String("")
	enc.EndRow()
	if err := c.Insert(ctx, EventsTable, EventColumns, enc.Bytes()); err != nil {
		t.Fatal(err)
	}

	type row struct {
		Time       string `json:"time"`
		Kind       string `json:"kind"`
		Action     string `json:"action"`
		Subscriber string `json:"subscriber"`
		External   string `json:"external"`
		Port       uint16 `json:"external_port"`
		End        uint16 `json:"external_port_end"`
	}
	var rows []row
	err = c.Query(ctx, "SELECT time, kind, action, subscriber, external, external_port, external_port_end FROM natlog_test.nat_events WHERE external = {ip:IPv4} AND external_port <= {p:UInt16} AND external_port_end >= {p:UInt16}",
		map[string]string{"ip": "203.0.113.9", "p": "1100"}, func(raw json.RawMessage) error {
			var r row
			if err := json.Unmarshal(raw, &r); err != nil {
				return err
			}
			rows = append(rows, r)
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	r := rows[0]
	if r.Kind != "port_block" || r.Action != "create" || r.Subscriber != "::ffff:100.64.1.2" || r.External != "203.0.113.9" || r.Port != 1024 || r.End != 1535 {
		t.Errorf("row = %+v", r)
	}
	if r.Time != now.Format("2006-01-02 15:04:05.000") {
		t.Errorf("time = %q, want %q", r.Time, now.Format("2006-01-02 15:04:05.000"))
	}

	// A parameter that is not of the declared type is refused by the
	// server, which is the point of server-side parameters.
	err = c.Query(ctx, "SELECT 1 FROM natlog_test.nat_events WHERE external = {ip:IPv4}", map[string]string{"ip": "1' OR 1=1"}, func(json.RawMessage) error { return nil })
	if err == nil {
		t.Error("malformed parameter accepted")
	}
	// TTL on the table follows the setting.
	var ddl string
	err = c.Query(ctx, "SELECT create_table_query AS q FROM system.tables WHERE database = 'natlog_test' AND name = {t:String}", map[string]string{"t": EventsTable}, func(raw json.RawMessage) error {
		var r struct {
			Q string `json:"q"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		ddl = r.Q
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !contains(ddl, "toIntervalDay(60)") {
		t.Errorf("TTL not updated to 60 days: %s", ddl)
	}
	_ = c.ExecDefaultDB(ctx, "DROP DATABASE IF EXISTS natlog_test")
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 || indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
