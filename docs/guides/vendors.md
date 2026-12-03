# Vendors and grammars

natlog knows a vendor by a grammar: a YAML file that says how to recognise
the vendor's lines and which fields to pull from them. The grammars natlog
ships are embedded in the binary; `natlog vendors` lists them. A directory
named by `grammars_dir` adds more or replaces a shipped one with the same
`vendor` name, so a device whose wording changed is fixed with a file and a
restart, not a release.

## Shipped grammars

| Vendor | Logs read | Notes |
|---|---|---|
| `nfware` | NFWare vCGNAT syslog: session, port, port block and address mapping | The `A`/`D` letter is the action. |
| `a10_thunder` | A10 Thunder CGN ASCII syslog: session, port, Fixed-NAT port ranges | `NAT-TCP-C:` is read as the syslog tag by receivers; the grammar puts it back. |
| `a10_thunder_cef` | A10 Thunder CGN in CEF: port, session, port batch | Matches on the `A10` vendor field, so it works whether or not the receiver consumed `CEF:` as the tag. |
| `juniper_srx` | Juniper SRX and MX-SPC3 structured syslog: `RT_FLOW_SESSION_CREATE`/`CLOSE`, `RT_SRC_NAT_PBA_ALLOC`/`INTERIM`/`RELEASE` | PBA messages carry their own time (`epoch-time-64`, hexadecimal), which is used. |
| `juniper_mx_ms` | Juniper MX MS-MPC and MS-MIC: `ASP_NAT_PORT_BLOCK_ALLOC`/`ACTIVE`/`RELEASE` | The trailing hexadecimal word is the allocation time and is used. |
| `f5_bigip` | F5 BIG-IP CGNAT (LSN) high-speed logging: `LSN_ADD`/`DELETE`, `LSN_INBOUND_*`, `LSN_PB_ADD`/`DELETE` | The route domain after `%` becomes the VRF. |
| `sixwind` | 6WIND VSR fp-cgnat: `NEW CONN`/`DESTROY CONN`, `USER ... NEW BLOCK`/`DESTROY BLOCK` | The back flow's destination is the translated address. |
| `mikrotik` | RouterOS srcnat rule logging | Creation only; RouterOS does not log the end of a connection. |

The grammars were written from each vendor's published format and are
tested on lines in that format. A line from a real device that does not
match is worth an issue with the line in it.

## Trying a grammar

```sh
natlog test -vendor nfware /var/log/cgnat/nfware.log
natlog test -vendor nfware -raw < lines-without-syslog-headers.txt
```

Each line is printed as the event it became, or as `unmatched` or `error`
with the reason. The exit status is non-zero when any line was missed, so
a sample log in CI proves a grammar. `-grammars-dir` tries your own files.

## What a grammar does

![One NFWare syslog datagram through header parsing, the nfware grammar's prefilter and rules, value mapping and validation, becoming a port block create event](../assets/images/line-to-event.png)

Every step is data an operator can see: the header fields, the rule that
fired, the captures, the mapped action. The grammar file declares steps 3
and 4; the rest is the same for every vendor.

## Writing a grammar

```yaml
vendor: example
description: Example CGNAT syslog
# A substring every line of this vendor contains. A line without it is
# refused before any rule runs. Optional, but it is what keeps a listener
# shared by several vendors cheap.
match: " NAT "
# When the vendor's message starts with a word and a colon that syslog
# receivers take for the program tag ("NAT-TCP-C: ..."), set this and the
# tag is put back in front of the text before matching.
program_in_message: false
# Vendor spellings of a field mapped to the canonical ones.
values:
  action:
    ADD: create
    DEL: delete
rules:
  - kind: session
    regex: '^NAT (?P<action>ADD|DEL) (?P<protocol>\d+) (?P<subscriber>[0-9.]+):(?P<subscriber_port>\d+) -> (?P<external>[0-9.]+):(?P<external_port>\d+) -> (?P<dest>[0-9.]+):(?P<dest_port>\d+)$'
  - kind: port_block
    when: " BLOCK "
    action: create
    regex: '^NAT BLOCK (?P<subscriber>[0-9.]+) (?P<external>[0-9.]+):(?P<external_port>\d+)-(?P<external_port_end>\d+)$'
```

Rules are tried in order; the first that fits wins. Each rule has:

- `kind`: `session`, `port`, `port_block` or `address`.
- `action`: `create`, `delete` or `update`, when the message does not
  carry one. A captured `action` field overrides it.
- `when`: a substring the line must contain for the rule to be tried. A
  cheap test before the expensive one.
- `format`: `regex` (default), `kv` or `cef`.

### regex

Named captures are the canonical field names; unnamed groups are ignored.
Go's RE2 syntax, so no backreferences or lookaround.

### kv

For `key="value"` and `key=value` messages such as Juniper's structured
syslog. `fields` maps canonical name to the message key; the rule fires
only when every mapped key is present.

```yaml
  - kind: port_block
    when: RT_SRC_NAT_PBA_ALLOC
    action: create
    format: kv
    time_format: epoch_hex
    fields:
      subscriber: internal-ip
      external: reflexive-ip
      external_port: block-port-low
      external_port_end: block-port-high
      time: epoch-time-64
```

### cef

For Common Event Format records. Extension keys are addressed by name;
header fields as `cef.vendor`, `cef.product`, `cef.version`, `cef.id`,
`cef.name` and `cef.severity`.

### Fields

| Field | Required for | Type |
|---|---|---|
| `action` | every kind unless the rule sets `action` | `create`, `delete`, `update` after `values` |
| `subscriber` | every kind | IPv4 or IPv6 address |
| `external` | every kind | IPv4 address |
| `dest` | `session` | IPv4 address |
| `subscriber_port`, `external_port`, `dest_port` | - | 0 to 65535 |
| `external_port_end` | `port_block` | the last port of the block; `external_port` is the first |
| `protocol` | - | IANA number or name (`tcp`, `udp`, `icmp`, ...) |
| `vrf` | - | free text |
| `username`, `session_id` | - | free text, for devices that log the RADIUS identity |
| `time` | - | with `time_format`: `epoch`, `epoch_ms`, `epoch_hex` or `rfc3339`; otherwise the syslog header's time is used |

A rule that matches but leaves a required field empty, or captures a value
that does not parse, is an error counted in
`natlog_parse_errors_total{vendor}` and logged at debug level with the
line. It is a grammar bug or a format change on the device, and
`natlog test` shows it.

## Contributing a grammar

Put the grammar in `internal/grammar/vendors/<vendor>.yml` and a sample in
`internal/grammar/testdata/<vendor>.log`, one line per rule in the form
the device sends after the syslog header, using documentation addresses
(100.64.0.0/10 for subscribers, 203.0.113.0/24 for translated addresses,
198.51.100.0/24 for destinations). `go test ./internal/grammar -update`
writes the golden file; read it line by line against the sample before
committing. The test then holds the grammar to that output.
