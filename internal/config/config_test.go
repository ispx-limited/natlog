package config

import (
	"strings"
	"testing"
)

func TestDefaultsFromEmptyFile(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil {
		t.Fatal(err)
	}
	if c.ClickHouse.URL != "http://127.0.0.1:8123" || c.ClickHouse.RetentionDays != 90 {
		t.Errorf("clickhouse defaults: %+v", c.ClickHouse)
	}
	if len(c.Inputs) != 1 || c.Inputs[0].Listen != "0.0.0.0:1514" || !*c.Inputs[0].UDP || !*c.Inputs[0].TCP {
		t.Errorf("input defaults: %+v", c.Inputs)
	}
	if len(c.Outputs) != 1 || c.Outputs[0].Type != "clickhouse" || c.Outputs[0].BatchRows != 100000 {
		t.Errorf("output defaults: %+v", c.Outputs)
	}
	if c.API.Listen != "127.0.0.1:8080" || c.Ops.Listen != "127.0.0.1:9100" {
		t.Errorf("listener defaults: %+v %+v", c.API, c.Ops)
	}
}

func TestEnvExpansion(t *testing.T) {
	t.Setenv("NATLOG_TEST_PW", "s3cret")
	c, err := Parse([]byte("clickhouse:\n  password: ${NATLOG_TEST_PW}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.ClickHouse.Password != "s3cret" {
		t.Errorf("password = %q", c.ClickHouse.Password)
	}
	_, err = Parse([]byte("clickhouse:\n  password: ${NATLOG_TEST_UNSET_VARIABLE}\n"))
	if err == nil || !strings.Contains(err.Error(), "NATLOG_TEST_UNSET_VARIABLE") {
		t.Errorf("unset variable not reported: %v", err)
	}
}

func TestValidation(t *testing.T) {
	bad := map[string]string{
		"unknown key":    "clickhouse:\n  urll: x\n",
		"unknown output": "outputs:\n  - type: kafka\n",
		"webhook no url": "outputs:\n  - type: webhook\n",
		"bad filter":     "outputs:\n  - type: stdout\n    filters:\n      - field: colour\n        equals: red\n",
		"two conditions": "outputs:\n  - type: stdout\n    filters:\n      - field: kind\n        equals: port\n        in: [port]\n",
		"bad cidr":       "outputs:\n  - type: stdout\n    filters:\n      - field: subscriber\n        cidr: 100.64.0.0/100\n",
		"short token":    "api:\n  tokens:\n    - name: a\n      token: short\n",
		"dup token":      "api:\n  tokens:\n    - name: a\n      token: 0123456789abcdef\n    - name: a\n      token: 0123456789abcdefg\n",
		"no transport":   "inputs:\n  - type: syslog\n    udp: false\n    tcp: false\n",
	}
	for name, src := range bad {
		if _, err := Parse([]byte(src)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	good := "inputs:\n  - listen: 0.0.0.0:514\n    vendors: [nfware]\noutputs:\n  - type: clickhouse\n  - type: webhook\n    url: http://localhost/x\n    filters:\n      - field: subscriber\n        cidr: 100.64.0.0/10\n      - field: kind\n        in: [port_block, address]\n        not: true\n"
	c, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if c.Outputs[1].Timeout == 0 || c.Outputs[1].BatchRows != 500 {
		t.Errorf("webhook defaults: %+v", c.Outputs[1])
	}
}
