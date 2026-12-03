// Package config reads natlog.yml. The file is YAML with ${VAR} expanded
// from the environment before parsing, so secrets stay out of it. Every
// value has a default that is safe on one machine, and anything that must
// be set is reported at startup with the key that is missing.
package config

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the whole file.
type Config struct {
	ClickHouse ClickHouse `yaml:"clickhouse"`
	// GrammarsDir holds vendor grammars that add to or replace the shipped
	// ones.
	GrammarsDir string   `yaml:"grammars_dir"`
	Inputs      []Input  `yaml:"inputs"`
	Outputs     []Output `yaml:"outputs"`
	API         API      `yaml:"api"`
	Ops         Ops      `yaml:"ops"`
	// Workers parse lines in parallel. Zero means one per CPU.
	Workers int `yaml:"workers"`
	// Queue is how many parsed events wait for the outputs before inputs
	// drop. It is the burst buffer in memory; the spool is the one on disk.
	Queue int `yaml:"queue"`
}

// ClickHouse is the store, shared by the clickhouse output and the API.
type ClickHouse struct {
	URL                string        `yaml:"url"`
	Database           string        `yaml:"database"`
	Username           string        `yaml:"username"`
	Password           string        `yaml:"password"`
	InsecureSkipVerify bool          `yaml:"insecure_skip_verify"`
	Timeout            time.Duration `yaml:"timeout"`
	// RetentionDays is how long events are kept. It is applied as the
	// table TTL on every start, so a change here is a change in the store.
	RetentionDays int `yaml:"retention_days"`
	// AuditRetentionDays is how long the record of lookups is kept.
	AuditRetentionDays int `yaml:"audit_retention_days"`
}

// Input is one listener.
type Input struct {
	Type   string `yaml:"type"`
	Listen string `yaml:"listen"`
	UDP    *bool  `yaml:"udp"`
	TCP    *bool  `yaml:"tcp"`
	// Vendors restricts which grammars this listener tries. Empty means
	// every grammar natlog knows, each prefiltered by its match string.
	Vendors []string `yaml:"vendors"`
	Readers int      `yaml:"readers"`
}

// Output is one destination.
type Output struct {
	Type string `yaml:"type"`
	// Filters keep only events that pass every rule.
	Filters []Filter `yaml:"filters"`

	// clickhouse and webhook
	BatchRows     int           `yaml:"batch_rows"`
	FlushInterval time.Duration `yaml:"flush_interval"`
	SpoolDir      string        `yaml:"spool_dir"`
	SpoolMaxMB    int64         `yaml:"spool_max_mb"`

	// webhook
	URL     string            `yaml:"url"`
	Headers map[string]string `yaml:"headers"`
	Timeout time.Duration     `yaml:"timeout"`
	// Fields is an allowlist of event fields to send; empty sends all.
	Fields []string `yaml:"fields"`
}

// Filter is one condition on an event field.
type Filter struct {
	Field string `yaml:"field"`
	// Equals matches the field's string form exactly.
	Equals string `yaml:"equals"`
	// In matches any of several values.
	In []string `yaml:"in"`
	// CIDR matches an address field inside a prefix.
	CIDR string `yaml:"cidr"`
	// Not inverts the condition.
	Not bool `yaml:"not"`
}

// API is the lookup service.
type API struct {
	Listen string  `yaml:"listen"`
	Tokens []Token `yaml:"tokens"`
	// Lookback is how far before the asked time a lookup reads for the
	// create that opened a mapping. Port blocks can be held for days.
	Lookback time.Duration `yaml:"lookback"`
	// Lookahead is how far after the asked time a lookup reads for the
	// delete that closed it.
	Lookahead time.Duration `yaml:"lookahead"`
	// MaxRows bounds any one answer.
	MaxRows int `yaml:"max_rows"`
}

// Token is one API principal.
type Token struct {
	Name  string `yaml:"name"`
	Token string `yaml:"token"`
}

// Ops is the health and metrics listener.
type Ops struct {
	Listen string `yaml:"listen"`
}

// Load reads and checks a file.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse reads and checks YAML text.
func Parse(b []byte) (*Config, error) {
	text, err := expandEnv(string(b))
	if err != nil {
		return nil, err
	}
	var c Config
	dec := yaml.NewDecoder(strings.NewReader(text))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, os.ErrNotExist) {
		if err.Error() != "EOF" {
			return nil, fmt.Errorf("config: %w", err)
		}
	}
	c.defaults()
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	return &c, nil
}

// expandEnv replaces ${NAME} with the environment, and refuses a name that
// is unset rather than silently writing an empty string into a password.
func expandEnv(s string) (string, error) {
	var missing []string
	out := os.Expand(s, func(name string) string {
		v, ok := os.LookupEnv(name)
		if !ok {
			missing = append(missing, name)
		}
		return v
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("config: environment variable %s is not set", strings.Join(missing, ", "))
	}
	return out, nil
}

func (c *Config) defaults() {
	if c.ClickHouse.URL == "" {
		c.ClickHouse.URL = "http://127.0.0.1:8123"
	}
	if c.ClickHouse.Database == "" {
		c.ClickHouse.Database = "natlog"
	}
	if c.ClickHouse.RetentionDays == 0 {
		c.ClickHouse.RetentionDays = 90
	}
	if c.ClickHouse.AuditRetentionDays == 0 {
		c.ClickHouse.AuditRetentionDays = 730
	}
	if c.ClickHouse.Timeout == 0 {
		c.ClickHouse.Timeout = 60 * time.Second
	}
	if len(c.Inputs) == 0 {
		c.Inputs = []Input{{Type: "syslog"}}
	}
	for i := range c.Inputs {
		in := &c.Inputs[i]
		if in.Type == "" {
			in.Type = "syslog"
		}
		if in.Listen == "" {
			in.Listen = "0.0.0.0:1514"
		}
		if in.UDP == nil {
			in.UDP = ptr(true)
		}
		if in.TCP == nil {
			in.TCP = ptr(true)
		}
		if in.Readers == 0 {
			in.Readers = 2
		}
	}
	if len(c.Outputs) == 0 {
		c.Outputs = []Output{{Type: "clickhouse"}}
	}
	for i := range c.Outputs {
		o := &c.Outputs[i]
		switch o.Type {
		case "clickhouse":
			if o.BatchRows == 0 {
				o.BatchRows = 100000
			}
			if o.FlushInterval == 0 {
				o.FlushInterval = 2 * time.Second
			}
			if o.SpoolDir == "" {
				o.SpoolDir = "/var/lib/natlog/spool"
			}
			if o.SpoolMaxMB == 0 {
				o.SpoolMaxMB = 10240
			}
		case "webhook":
			if o.BatchRows == 0 {
				o.BatchRows = 500
			}
			if o.FlushInterval == 0 {
				o.FlushInterval = time.Second
			}
			if o.Timeout == 0 {
				o.Timeout = 10 * time.Second
			}
		}
	}
	if c.API.Listen == "" {
		c.API.Listen = "127.0.0.1:8080"
	}
	if c.API.Lookback == 0 {
		c.API.Lookback = 24 * time.Hour
	}
	if c.API.Lookahead == 0 {
		c.API.Lookahead = time.Hour
	}
	if c.API.MaxRows == 0 {
		c.API.MaxRows = 10000
	}
	if c.Ops.Listen == "" {
		c.Ops.Listen = "127.0.0.1:9100"
	}
	if c.Queue == 0 {
		c.Queue = 200000
	}
}

func ptr[T any](v T) *T { return &v }

var filterFields = map[string]bool{
	"host": true, "vendor": true, "kind": true, "action": true, "vrf": true, "protocol": true,
	"subscriber": true, "external": true, "dest": true, "username": true, "nas": true,
}

func (c *Config) validate() error {
	for i, in := range c.Inputs {
		if in.Type != "syslog" {
			return fmt.Errorf("inputs[%d]: unknown type %q (syslog)", i, in.Type)
		}
		if !*in.UDP && !*in.TCP {
			return fmt.Errorf("inputs[%d]: neither udp nor tcp enabled", i)
		}
	}
	for i, o := range c.Outputs {
		switch o.Type {
		case "clickhouse", "stdout":
		case "webhook":
			if o.URL == "" {
				return fmt.Errorf("outputs[%d]: webhook needs a url", i)
			}
		default:
			return fmt.Errorf("outputs[%d]: unknown type %q (clickhouse, webhook or stdout)", i, o.Type)
		}
		for j, f := range o.Filters {
			if !filterFields[f.Field] {
				return fmt.Errorf("outputs[%d].filters[%d]: unknown field %q", i, j, f.Field)
			}
			n := 0
			if f.Equals != "" {
				n++
			}
			if len(f.In) > 0 {
				n++
			}
			if f.CIDR != "" {
				n++
				if _, err := netip.ParsePrefix(f.CIDR); err != nil {
					return fmt.Errorf("outputs[%d].filters[%d]: cidr: %w", i, j, err)
				}
			}
			if n != 1 {
				return fmt.Errorf("outputs[%d].filters[%d]: give exactly one of equals, in or cidr", i, j)
			}
		}
	}
	seen := map[string]bool{}
	for i, t := range c.API.Tokens {
		if t.Name == "" || t.Token == "" {
			return fmt.Errorf("api.tokens[%d]: name and token are required", i)
		}
		if len(t.Token) < 16 {
			return fmt.Errorf("api.tokens[%d] (%s): token is shorter than 16 characters", i, t.Name)
		}
		if seen[t.Name] {
			return fmt.Errorf("api.tokens[%d]: duplicate name %q", i, t.Name)
		}
		seen[t.Name] = true
	}
	if c.ClickHouse.RetentionDays < 1 || c.ClickHouse.AuditRetentionDays < 1 {
		return errors.New("clickhouse: retention_days and audit_retention_days must be at least 1")
	}
	return nil
}
