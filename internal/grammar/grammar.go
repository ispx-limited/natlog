// Package grammar turns a vendor's log line into an event.Event by following
// a declaration rather than code. A grammar names the vendor, an optional
// substring every line of that vendor contains, and an ordered list of rules.
// Each rule says which kind of event it yields and how to pull the fields
// out: a regular expression with named captures, a key="value" message, or
// a CEF record. Value maps turn vendor spellings ("A", "D", "LSN_ADD") into
// the canonical ones, and a rule may read the event time from a field when
// the message carries one.
//
// The grammars natlog ships live in vendors/ and are embedded in the binary.
// An operator adds a vendor by dropping a file in a directory, and proves it
// with "natlog test" against a sample log.
package grammar

import (
	"embed"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/ispx-limited/natlog/internal/event"
)

//go:embed vendors/*.yml
var shipped embed.FS

// Line is what a transport hands the grammar: the message with any syslog
// header already removed, and what the header said.
type Line struct {
	Text string
	// Time from the transport header. A rule with a time field overrides it.
	Time time.Time
	// Host is the device, as the syslog header named it or the source
	// address when it did not.
	Host string
	// Program is the syslog tag or app-name, when the header carried one.
	Program string
}

// Field identifies a canonical field a rule can set.
type Field uint8

// The canonical fields, in the order they are indexed inside a parse.
const (
	FieldAction Field = iota
	FieldVRF
	FieldProtocol
	FieldSubscriber
	FieldSubscriberPort
	FieldExternal
	FieldExternalPort
	FieldExternalPortEnd
	FieldDest
	FieldDestPort
	FieldUsername
	FieldSessionID
	FieldTime
	fieldCount
)

var fieldNames = map[string]Field{
	"action":            FieldAction,
	"vrf":               FieldVRF,
	"protocol":          FieldProtocol,
	"subscriber":        FieldSubscriber,
	"subscriber_port":   FieldSubscriberPort,
	"external":          FieldExternal,
	"external_port":     FieldExternalPort,
	"external_port_end": FieldExternalPortEnd,
	"dest":              FieldDest,
	"dest_port":         FieldDestPort,
	"username":          FieldUsername,
	"session_id":        FieldSessionID,
	"time":              FieldTime,
}

// Spec is a grammar as written in YAML.
type Spec struct {
	Vendor      string `yaml:"vendor"`
	Description string `yaml:"description"`
	// Match is a substring every line of this vendor contains. A line
	// without it is refused before any rule runs, which is what keeps a
	// listener shared by several vendors cheap.
	Match string `yaml:"match"`
	// Values maps a vendor's spelling of a field to the canonical one, per
	// field: values.action: {A: create, D: delete}.
	Values map[string]map[string]string `yaml:"values"`
	// ProgramInMessage says the vendor's message starts with a word and a
	// colon that a syslog receiver reads as the program tag ("NAT-TCP-C:
	// ..."), so the tag is put back in front of the text before matching.
	ProgramInMessage bool       `yaml:"program_in_message"`
	Rules            []RuleSpec `yaml:"rules"`
}

// RuleSpec is one rule as written in YAML.
type RuleSpec struct {
	// Kind of event the rule yields: session, port, port_block or address.
	Kind string `yaml:"kind"`
	// Action when the message does not carry one: create, delete or update.
	Action string `yaml:"action"`
	// When is a substring the line must contain for this rule to apply. It
	// is the cheap test that picks a rule before the expensive one runs.
	When string `yaml:"when"`
	// Format is regex (the default), kv or cef.
	Format string `yaml:"format"`
	// Regex, for the regex format: named captures are canonical field
	// names, unnamed groups are ignored.
	Regex string `yaml:"regex"`
	// Fields, for kv and cef: canonical field name to the key in the
	// message. For cef, the header positions are addressed as
	// cef.vendor, cef.product, cef.version, cef.id, cef.name and
	// cef.severity.
	Fields map[string]string `yaml:"fields"`
	// TimeFormat says how a captured time field reads: epoch, epoch_ms,
	// epoch_hex or rfc3339. Required when a rule captures time.
	TimeFormat string `yaml:"time_format"`
}

// Grammar is a compiled Spec.
type Grammar struct {
	Vendor           string
	Description      string
	match            string
	programInMessage bool
	values           [fieldCount]map[string]string
	rules            []rule
}

type rule struct {
	kind       event.Kind
	action     event.Action
	when       string
	format     string
	re         *regexp.Regexp
	reFields   []Field // capture index to field, FieldTime+1 (fieldCount) for ignored
	kvFields   []kvField
	timeFormat string
}

type kvField struct {
	field Field
	key   string
}

// Compile checks a Spec and prepares it for parsing. Every mistake a grammar
// author can make is reported here, with the vendor and rule it is in, so
// a bad grammar fails at startup and never silently drops lines.
func Compile(s *Spec) (*Grammar, error) {
	if s.Vendor == "" {
		return nil, fmt.Errorf("grammar has no vendor name")
	}
	if len(s.Rules) == 0 {
		return nil, fmt.Errorf("grammar %s has no rules", s.Vendor)
	}
	g := &Grammar{Vendor: s.Vendor, Description: s.Description, match: s.Match, programInMessage: s.ProgramInMessage}
	for name, m := range s.Values {
		f, ok := fieldNames[name]
		if !ok {
			return nil, fmt.Errorf("grammar %s: values for unknown field %q", s.Vendor, name)
		}
		g.values[f] = m
	}
	for i := range s.Rules {
		r, err := compileRule(&s.Rules[i])
		if err != nil {
			return nil, fmt.Errorf("grammar %s rule %d: %w", s.Vendor, i+1, err)
		}
		g.rules = append(g.rules, r)
	}
	return g, nil
}

func compileRule(rs *RuleSpec) (rule, error) {
	var r rule
	kind, err := event.ParseKind(rs.Kind)
	if err != nil {
		return r, err
	}
	r.kind = kind
	if rs.Action != "" {
		a, err := event.ParseAction(rs.Action)
		if err != nil {
			return r, err
		}
		r.action = a
	}
	r.when = rs.When
	r.timeFormat = rs.TimeFormat
	r.format = rs.Format
	if r.format == "" {
		r.format = "regex"
	}
	switch r.format {
	case "regex":
		if rs.Regex == "" {
			return r, fmt.Errorf("regex format needs a regex")
		}
		re, err := regexp.Compile(rs.Regex)
		if err != nil {
			return r, fmt.Errorf("regex does not compile: %w", err)
		}
		r.re = re
		names := re.SubexpNames()
		r.reFields = make([]Field, len(names))
		var sawTime bool
		for i, n := range names {
			if n == "" {
				r.reFields[i] = fieldCount
				continue
			}
			f, ok := fieldNames[n]
			if !ok {
				return r, fmt.Errorf("capture %q is not a field", n)
			}
			r.reFields[i] = f
			sawTime = sawTime || f == FieldTime
		}
		if sawTime && r.timeFormat == "" {
			return r, fmt.Errorf("rule captures time but has no time_format")
		}
	case "kv", "cef":
		if len(rs.Fields) == 0 {
			return r, fmt.Errorf("%s format needs fields", r.format)
		}
		names := make([]string, 0, len(rs.Fields))
		for n := range rs.Fields {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			f, ok := fieldNames[n]
			if !ok {
				return r, fmt.Errorf("field %q is not a field", n)
			}
			if f == FieldTime && r.timeFormat == "" {
				return r, fmt.Errorf("rule reads time but has no time_format")
			}
			r.kvFields = append(r.kvFields, kvField{field: f, key: rs.Fields[n]})
		}
	default:
		return r, fmt.Errorf("unknown format %q (regex, kv or cef)", rs.Format)
	}
	if r.timeFormat != "" {
		switch r.timeFormat {
		case "epoch", "epoch_ms", "epoch_hex", "rfc3339":
		default:
			return r, fmt.Errorf("unknown time_format %q (epoch, epoch_ms, epoch_hex or rfc3339)", r.timeFormat)
		}
	}
	return r, nil
}

// Matches reports whether a line could belong to this vendor at all, by the
// grammar's match substring. A grammar without one claims every line.
func (g *Grammar) Matches(l Line) bool {
	return g.match == "" || strings.Contains(g.text(l), g.match)
}

// text is the message as the rules see it.
func (g *Grammar) text(l Line) string {
	if g.programInMessage && l.Program != "" {
		return l.Program + ": " + l.Text
	}
	return l.Text
}

// Parse applies the grammar to a line. ok is false when no rule matched,
// which is not an error: a device logs plenty natlog does not want. err is
// set when a rule matched but the fields it produced do not make an event,
// which is a grammar bug or a format change on the device, and worth
// counting.
func (g *Grammar) Parse(l Line) (ev event.Event, ok bool, err error) {
	text := g.text(l)
	for i := range g.rules {
		r := &g.rules[i]
		if r.when != "" && !strings.Contains(text, r.when) {
			continue
		}
		var vals [fieldCount]string
		var set [fieldCount]bool
		switch r.format {
		case "regex":
			m := r.re.FindStringSubmatchIndex(text)
			if m == nil {
				continue
			}
			for ci, f := range r.reFields {
				if f == fieldCount || m[2*ci] < 0 {
					continue
				}
				vals[f] = text[m[2*ci]:m[2*ci+1]]
				set[f] = true
			}
		case "kv":
			if !extractKV(text, r.kvFields, &vals, &set) {
				continue
			}
		case "cef":
			if !extractCEF(text, r.kvFields, &vals, &set) {
				continue
			}
		}
		ev, err = g.build(r, l, &vals, &set)
		return ev, true, err
	}
	return event.Event{}, false, nil
}

func (g *Grammar) build(r *rule, l Line, vals *[fieldCount]string, set *[fieldCount]bool) (event.Event, error) {
	ev := event.Event{Time: l.Time, Host: l.Host, Vendor: g.Vendor, Kind: r.kind, Action: r.action}
	for f := Field(0); f < fieldCount; f++ {
		if !set[f] {
			continue
		}
		v := vals[f]
		if m := g.values[f]; m != nil {
			if mapped, ok := m[v]; ok {
				v = mapped
			}
		}
		var err error
		switch f {
		case FieldAction:
			ev.Action, err = event.ParseAction(v)
		case FieldVRF:
			ev.VRF = v
		case FieldProtocol:
			ev.Protocol, err = event.ParseProtocol(v)
		case FieldSubscriber:
			ev.Subscriber, err = parseAddr(v)
		case FieldSubscriberPort:
			ev.SubscriberPort, err = parsePort(v)
		case FieldExternal:
			ev.External, err = parseAddr(v)
		case FieldExternalPort:
			ev.ExternalPort, err = parsePort(v)
		case FieldExternalPortEnd:
			ev.ExternalPortEnd, err = parsePort(v)
		case FieldDest:
			ev.Dest, err = parseAddr(v)
		case FieldDestPort:
			ev.DestPort, err = parsePort(v)
		case FieldUsername:
			ev.Username = v
		case FieldSessionID:
			ev.SessionID = v
		case FieldTime:
			ev.Time, err = parseTime(v, r.timeFormat)
		}
		if err != nil {
			return ev, fmt.Errorf("%s %s: %w", g.Vendor, r.kind, err)
		}
	}
	if err := ev.Validate(); err != nil {
		return ev, fmt.Errorf("%s %s: %w", g.Vendor, r.kind, err)
	}
	return ev, nil
}

func parseAddr(s string) (netip.Addr, error) {
	a, err := netip.ParseAddr(s)
	if err != nil {
		return a, fmt.Errorf("address %q: %w", s, err)
	}
	return a.Unmap(), nil
}

func parsePort(s string) (uint16, error) {
	n, err := strconv.ParseUint(s, 10, 16)
	if err != nil {
		return 0, fmt.Errorf("port %q: %w", s, err)
	}
	return uint16(n), nil
}

func parseTime(s, format string) (time.Time, error) {
	switch format {
	case "epoch":
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("time %q: %w", s, err)
		}
		return time.Unix(n, 0).UTC(), nil
	case "epoch_ms":
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("time %q: %w", s, err)
		}
		return time.UnixMilli(n).UTC(), nil
	case "epoch_hex":
		n, err := strconv.ParseInt(s, 16, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("time %q: %w", s, err)
		}
		return time.Unix(n, 0).UTC(), nil
	case "rfc3339":
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return time.Time{}, fmt.Errorf("time %q: %w", s, err)
		}
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("unknown time format %q", format)
}

// extractKV reads key=value and key="value" pairs. Keys are matched as
// whole tokens, so a key that is a suffix of another (port, nat-source-port)
// is not confused with it. Returns false when any wanted key is absent, so
// a rule only fires on a message that carries what it maps.
func extractKV(text string, wanted []kvField, vals *[fieldCount]string, set *[fieldCount]bool) bool {
	for _, w := range wanted {
		v, ok := kvValue(text, w.key)
		if !ok {
			return false
		}
		vals[w.field] = v
		set[w.field] = true
	}
	return true
}

func kvValue(text, key string) (string, bool) {
	from := 0
	for {
		i := strings.Index(text[from:], key+"=")
		if i < 0 {
			return "", false
		}
		i += from
		// A key starts the text or follows a separator.
		if i > 0 {
			switch text[i-1] {
			case ' ', '[', '\t', ',':
			default:
				from = i + len(key) + 1
				continue
			}
		}
		rest := text[i+len(key)+1:]
		if strings.HasPrefix(rest, `"`) {
			end := strings.IndexByte(rest[1:], '"')
			if end < 0 {
				return "", false
			}
			return rest[1 : 1+end], true
		}
		end := strings.IndexAny(rest, " ]\t,")
		if end < 0 {
			return rest, true
		}
		return rest[:end], true
	}
}

// extractCEF reads a CEF record: a pipe-delimited header of seven fields
// followed by the extension, where the extension is key=value pairs
// separated by spaces and a value runs until the next " key=". Header
// fields are addressed as cef.vendor, cef.product, cef.version, cef.id,
// cef.name and cef.severity. A syslog receiver reads "CEF:" as the
// program tag and hands over the text from the version on, so a record
// starting with "<digit>|" is accepted as well.
func extractCEF(text string, wanted []kvField, vals *[fieldCount]string, set *[fieldCount]bool) bool {
	rest := text
	if start := strings.Index(text, "CEF:"); start >= 0 {
		rest = text[start:]
	} else if len(text) < 2 || text[0] < '0' || text[0] > '9' || text[1] != '|' {
		return false
	}
	var header [8]string
	for i := 0; i < 7; i++ {
		j := cefPipe(rest)
		if j < 0 {
			return false
		}
		header[i] = rest[:j]
		rest = rest[j+1:]
	}
	header[7] = rest
	for _, w := range wanted {
		var v string
		var ok bool
		switch w.key {
		case "cef.vendor":
			v, ok = header[1], true
		case "cef.product":
			v, ok = header[2], true
		case "cef.version":
			v, ok = header[3], true
		case "cef.id":
			v, ok = header[4], true
		case "cef.name":
			v, ok = header[5], true
		case "cef.severity":
			v, ok = header[6], true
		default:
			v, ok = cefExtension(header[7], w.key)
		}
		if !ok {
			return false
		}
		vals[w.field] = v
		set[w.field] = true
	}
	return true
}

// cefPipe finds the next unescaped pipe.
func cefPipe(s string) int {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '|':
			return i
		}
	}
	return -1
}

// cefExtension finds key in a CEF extension. A value runs until the next
// token that looks like a key, so values with spaces survive.
func cefExtension(ext, key string) (string, bool) {
	from := 0
	for {
		i := strings.Index(ext[from:], key+"=")
		if i < 0 {
			return "", false
		}
		i += from
		if i > 0 && ext[i-1] != ' ' {
			from = i + len(key) + 1
			continue
		}
		rest := ext[i+len(key)+1:]
		end := len(rest)
		for j := 0; j < len(rest); j++ {
			if rest[j] != ' ' {
				continue
			}
			// The next token is a key if it has an '=' before any space.
			k := j + 1
			for k < len(rest) && rest[k] != ' ' && rest[k] != '=' {
				k++
			}
			if k < len(rest) && rest[k] == '=' && k > j+1 {
				end = j
				break
			}
		}
		return strings.TrimSpace(rest[:end]), true
	}
}

// Load reads a grammar file.
func Load(path string) (*Grammar, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Decode(b, path)
}

// Decode compiles a grammar from its YAML.
func Decode(b []byte, name string) (*Grammar, error) {
	var s Spec
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	g, err := Compile(&s)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return g, nil
}

// Set is the grammars a deployment knows, by vendor name.
type Set map[string]*Grammar

// Shipped returns the grammars built into the binary.
func Shipped() (Set, error) {
	set := Set{}
	err := fs.WalkDir(shipped, "vendors", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := shipped.ReadFile(path)
		if err != nil {
			return err
		}
		g, err := Decode(b, path)
		if err != nil {
			return err
		}
		set[g.Vendor] = g
		return nil
	})
	return set, err
}

// LoadDir adds every .yml and .yaml file in dir to the set, replacing a
// shipped grammar of the same vendor name so an operator can fix one
// without waiting for a release.
func (s Set) LoadDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := filepath.Ext(e.Name())
		if ext != ".yml" && ext != ".yaml" {
			continue
		}
		g, err := Load(filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		s[g.Vendor] = g
	}
	return nil
}

// Names lists the vendors in the set, sorted.
func (s Set) Names() []string {
	names := make([]string, 0, len(s))
	for n := range s {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
