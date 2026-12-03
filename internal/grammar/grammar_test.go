package grammar

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ispx-limited/natlog/internal/event"
)

var update = flag.Bool("update", false, "rewrite the golden files from the current output")

// golden is the JSON shape a parsed line is compared against.
type golden struct {
	Kind, Action      string
	Time              string `json:",omitempty"`
	VRF               string `json:",omitempty"`
	Protocol          uint8
	Subscriber        string
	SubscriberPort    uint16 `json:",omitempty"`
	External          string
	ExternalPort      uint16 `json:",omitempty"`
	ExternalPortEnd   uint16 `json:",omitempty"`
	Dest              string `json:",omitempty"`
	DestPort          uint16 `json:",omitempty"`
	Username, Session string `json:",omitempty"`
}

var transportTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func toGolden(ev event.Event) golden {
	g := golden{
		Kind: ev.Kind.String(), Action: ev.Action.String(), VRF: ev.VRF, Protocol: ev.Protocol,
		Subscriber: ev.Subscriber.String(), SubscriberPort: ev.SubscriberPort,
		External: ev.External.String(), ExternalPort: ev.ExternalPort, ExternalPortEnd: ev.ExternalPortEnd,
		DestPort: ev.DestPort, Username: ev.Username, Session: ev.SessionID,
	}
	if ev.Dest.IsValid() {
		g.Dest = ev.Dest.String()
	}
	// Only a time the message carried is interesting; the transport time
	// is the same for every line.
	if !ev.Time.Equal(transportTime) {
		g.Time = ev.Time.UTC().Format(time.RFC3339)
	}
	return g
}

// TestShippedGrammarsAgainstSamples runs every shipped grammar over its
// sample log: every line must match a rule and produce a valid event, and
// the events must equal the golden file. Run with -update after a
// deliberate grammar change and read the diff.
func TestShippedGrammarsAgainstSamples(t *testing.T) {
	set, err := Shipped()
	if err != nil {
		t.Fatal(err)
	}
	for _, vendor := range set.Names() {
		g := set[vendor]
		t.Run(vendor, func(t *testing.T) {
			f, err := os.Open(filepath.Join("testdata", vendor+".log"))
			if err != nil {
				t.Fatalf("every shipped grammar needs a sample log: %v", err)
			}
			defer func() { _ = f.Close() }()
			var out bytes.Buffer
			enc := json.NewEncoder(&out)
			sc := bufio.NewScanner(f)
			n := 0
			for sc.Scan() {
				line := sc.Text()
				if line == "" {
					continue
				}
				n++
				if !g.Matches(Line{Text: line}) {
					t.Errorf("line %d does not pass the match prefilter: %s", n, line)
					continue
				}
				ev, ok, err := g.Parse(Line{Text: line, Time: transportTime, Host: "cgn1"})
				if err != nil {
					t.Errorf("line %d: %v", n, err)
					continue
				}
				if !ok {
					t.Errorf("line %d matched no rule: %s", n, line)
					continue
				}
				if ev.Vendor != vendor || ev.Host != "cgn1" {
					t.Errorf("line %d: vendor/host not carried: %q %q", n, ev.Vendor, ev.Host)
				}
				if err := enc.Encode(toGolden(ev)); err != nil {
					t.Fatal(err)
				}
			}
			if n == 0 {
				t.Fatal("sample log is empty")
			}
			goldenPath := filepath.Join("testdata", vendor+".golden.jsonl")
			if *update {
				if err := os.WriteFile(goldenPath, out.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(goldenPath)
			if err != nil {
				t.Fatalf("no golden file; run go test ./internal/grammar -update and review it: %v", err)
			}
			if !bytes.Equal(want, out.Bytes()) {
				t.Errorf("parsed events differ from %s:\n--- want\n%s--- got\n%s", goldenPath, want, out.Bytes())
			}
		})
	}
}

func TestProgramInMessage(t *testing.T) {
	set, err := Shipped()
	if err != nil {
		t.Fatal(err)
	}
	// As a syslog receiver delivers it: tag separated from the text.
	l := Line{Program: "NAT-UDP-C", Text: "100.64.1.11:53000<-->203.0.113.9:2001 to 198.51.100.53:53", Time: transportTime}
	ev, ok, err := set["a10_thunder"].Parse(l)
	if err != nil || !ok || ev.Kind != event.KindPort || ev.Protocol != 17 || ev.ExternalPort != 2001 {
		t.Errorf("tag not re-attached: ok=%v err=%v ev=%+v", ok, err, ev)
	}
	// A vendor without the flag ignores the program.
	l = Line{Program: "A", Text: "VRF 0 INT 100.64.10.23 EXT 203.0.113.19", Time: transportTime}
	if _, ok, _ := set["nfware"].Parse(l); ok {
		t.Error("nfware re-attached a program it should ignore")
	}
}

func TestLinesNoGrammarClaims(t *testing.T) {
	set, err := Shipped()
	if err != nil {
		t.Fatal(err)
	}
	noise := []string{
		"", "login: user admin from 10.0.0.1", "CGNAT Log listen on 5001",
		"RT_FLOW - RT_FLOW_SESSION_DENY [source-address=\"1.2.3.4\"]",
		"NAT-TCP-C: garbage",
	}
	for _, vendor := range set.Names() {
		for _, line := range noise {
			_, ok, err := set[vendor].Parse(Line{Text: line, Time: transportTime})
			if ok || err != nil {
				t.Errorf("%s claimed noise %q (ok=%v err=%v)", vendor, line, ok, err)
			}
		}
	}
}

func TestCompileRejectsMistakes(t *testing.T) {
	bad := []string{
		"vendor: x\nrules: []\n",
		"vendor: x\nrules:\n  - kind: nope\n    regex: a\n",
		"vendor: x\nrules:\n  - kind: session\n    regex: '(?P<colour>a)'\n",
		"vendor: x\nrules:\n  - kind: session\n    regex: '(?P<time>a)'\n",
		"vendor: x\nrules:\n  - kind: session\n    format: kv\n",
		"vendor: x\nrules:\n  - kind: session\n    format: csv\n    regex: a\n",
		"vendor: x\nvalues:\n  colour: {a: b}\nrules:\n  - kind: session\n    regex: a\n",
		"vendor: x\nrules:\n  - kind: session\n    regex: a\n    unknown_key: 1\n",
	}
	for _, src := range bad {
		if _, err := Decode([]byte(src), "test"); err == nil {
			t.Errorf("accepted:\n%s", src)
		}
	}
}

func TestParseReportsBadFieldValues(t *testing.T) {
	g, err := Decode([]byte(`
vendor: x
rules:
  - kind: port
    action: create
    regex: '^(?P<subscriber>\S+) (?P<external>\S+) (?P<external_port>\d+)$'
`), "test")
	if err != nil {
		t.Fatal(err)
	}
	_, ok, err := g.Parse(Line{Text: "100.64.0.1 203.0.113.1 70000", Time: transportTime})
	if !ok || err == nil {
		t.Errorf("port out of range not reported: ok=%v err=%v", ok, err)
	}
	_, ok, err = g.Parse(Line{Text: "not-an-address 203.0.113.1 80", Time: transportTime})
	if !ok || err == nil {
		t.Errorf("bad address not reported: ok=%v err=%v", ok, err)
	}
}

func TestKVValue(t *testing.T) {
	text := `[source-port="46776" nat-source-port="53328" port=1 name="a b" last=x]`
	cases := map[string]string{"source-port": "46776", "nat-source-port": "53328", "port": "1", "name": "a b", "last": "x"}
	for k, want := range cases {
		got, ok := kvValue(text, k)
		if !ok || got != want {
			t.Errorf("kvValue(%q) = %q, %v; want %q", k, got, ok, want)
		}
	}
	if _, ok := kvValue(text, "missing"); ok {
		t.Error("kvValue found a missing key")
	}
}

func TestCEFExtension(t *testing.T) {
	ext := `proto=TCP src=100.64.2.12 cn3=2303 cn3Label=Last Nat Port msg=a b=c rt=1700000000000`
	cases := map[string]string{"proto": "TCP", "src": "100.64.2.12", "cn3": "2303", "cn3Label": "Last Nat Port", "msg": "a", "b": "c", "rt": "1700000000000"}
	for k, want := range cases {
		got, ok := cefExtension(ext, k)
		if !ok || got != want {
			t.Errorf("cefExtension(%q) = %q, %v; want %q", k, got, ok, want)
		}
	}
	if _, ok := cefExtension(ext, "n3"); ok {
		t.Error("cefExtension matched a key suffix")
	}
	if cefPipe(`a\|b|c`) != 4 {
		t.Error("cefPipe did not skip the escaped pipe")
	}
}

func TestLoadDirOverridesShipped(t *testing.T) {
	set, err := Shipped()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	src := "vendor: nfware\nrules:\n  - kind: address\n    action: create\n    regex: '^(?P<subscriber>\\S+) (?P<external>\\S+)$'\n"
	if err := os.WriteFile(filepath.Join(dir, "nfware.yml"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := set.LoadDir(dir); err != nil {
		t.Fatal(err)
	}
	_, ok, err := set["nfware"].Parse(Line{Text: "100.64.0.1 203.0.113.1", Time: transportTime})
	if !ok || err != nil {
		t.Errorf("override not in effect: ok=%v err=%v", ok, err)
	}
}

func BenchmarkParse(b *testing.B) {
	set, err := Shipped()
	if err != nil {
		b.Fatal(err)
	}
	for _, vendor := range set.Names() {
		raw, err := os.ReadFile(filepath.Join("testdata", vendor+".log"))
		if err != nil {
			b.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		g := set[vendor]
		b.Run(vendor, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				l := lines[i%len(lines)]
				if _, ok, err := g.Parse(Line{Text: l, Time: transportTime}); !ok || err != nil {
					b.Fatalf("%q: ok=%v err=%v", l, ok, err)
				}
			}
		})
	}
}
