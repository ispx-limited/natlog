package pipeline

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/ispx-limited/natlog/internal/config"
	"github.com/ispx-limited/natlog/internal/grammar"
	"github.com/ispx-limited/natlog/internal/output"
)

// TestSyslogToWebhook runs the whole path: a UDP syslog line from a
// vendor, through the shipped grammar, to a webhook output.
func TestSyslogToWebhook(t *testing.T) {
	var mu sync.Mutex
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var batch []map[string]any
		_ = json.Unmarshal(b, &batch)
		mu.Lock()
		got = append(got, batch...)
		mu.Unlock()
	}))
	defer srv.Close()

	ln, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.LocalAddr().String()
	_ = ln.Close()

	cfg, err := config.Parse([]byte("inputs:\n  - listen: " + addr + "\n    tcp: false\noutputs:\n  - type: webhook\n    url: " + srv.URL + "\n    flush_interval: 20ms\n"))
	if err != nil {
		t.Fatal(err)
	}
	grammars, err := grammar.Shipped()
	if err != nil {
		t.Fatal(err)
	}
	o, err := output.New("webhook", &cfg.Outputs[0], nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(cfg, grammars, []output.Output{o})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- p.Run(ctx) }()

	conn, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	lines := []string{
		"<14>Mar  9 08:02:46 cgn1 A VRF 0 INT 100.64.10.22 EXT 203.0.113.18:1024-2047",
		"<190>Oct 18 10:23:27 mx1 (FPC Slot 1, PIC Slot 0) {ms10}[FWNAT]: ASP_NAT_PORT_BLOCK_ALLOC: 100.64.4.10 -> 203.0.113.40:1024-1535 0x5a5cbfd4",
		"<14>Mar  9 08:02:47 cgn1 something natlog does not understand",
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		// Until the listener is bound a connected UDP socket reports the
		// kernel's port unreachable as a write error; keep sending.
		for _, l := range lines {
			_, _ = conn.Write([]byte(l))
		}
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n >= 2 {
			break
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	vendors := map[string]bool{}
	for _, ev := range got {
		vendors[ev["vendor"].(string)] = true
		if ev["kind"] != "port_block" || ev["action"] != "create" {
			t.Errorf("unexpected event %v", ev)
		}
	}
	if !vendors["nfware"] || !vendors["juniper_mx_ms"] {
		t.Errorf("vendors seen: %v", vendors)
	}
}
