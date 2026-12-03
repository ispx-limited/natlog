package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/ispx-limited/natlog/internal/clickhouse"
	"github.com/ispx-limited/natlog/internal/config"
	"github.com/ispx-limited/natlog/internal/syslog"
)

// cmdTest replays a log file through one grammar. Every line is reported:
// an event as JSON, "unmatched" or "error" with the reason. It exits
// non-zero when any line did not become an event, so a sample log in CI
// proves a grammar.
func cmdTest(args []string) int {
	fs := flag.NewFlagSet("natlog test", flag.ContinueOnError)
	vendor := fs.String("vendor", "", "grammar to apply (required)")
	dir := fs.String("grammars-dir", "", "directory of grammars that add to or replace the shipped ones")
	raw := fs.Bool("raw", false, "lines have no syslog header")
	quiet := fs.Bool("quiet", false, "print only the summary")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: natlog test -vendor <name> [-grammars-dir dir] [-raw] [file ...]\n\nReads files, or standard input when none is given.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *vendor == "" {
		fs.Usage()
		return 2
	}
	set, err := loadGrammars(*dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "natlog:", err)
		return 1
	}
	g, ok := set[*vendor]
	if !ok {
		fmt.Fprintf(os.Stderr, "natlog: unknown vendor %q (known: %s)\n", *vendor, strings.Join(set.Names(), ", "))
		return 1
	}
	readers := []io.Reader{os.Stdin}
	if fs.NArg() > 0 {
		readers = readers[:0]
		for _, path := range fs.Args() {
			f, err := os.Open(path)
			if err != nil {
				fmt.Fprintln(os.Stderr, "natlog:", err)
				return 1
			}
			defer func() { _ = f.Close() }()
			readers = append(readers, f)
		}
	}
	out := bufio.NewWriter(os.Stdout)
	defer func() { _ = out.Flush() }()
	enc := json.NewEncoder(out)
	var total, events, unmatched, errors int
	now := time.Now()
	for _, r := range readers {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64*1024), 1<<20)
		for sc.Scan() {
			text := sc.Text()
			if strings.TrimSpace(text) == "" {
				continue
			}
			total++
			var m syslog.Message
			if *raw {
				m = syslog.Message{Text: text, Time: now, Host: "test"}
			} else {
				m = syslog.Parse(text, now)
				if m.Host == "" {
					m.Host = "test"
				}
			}
			l := grammarLine(m)
			if !g.Matches(l) {
				unmatched++
				if !*quiet {
					fmt.Fprintf(out, "unmatched (prefilter): %s\n", text)
				}
				continue
			}
			ev, ok, err := g.Parse(l)
			switch {
			case err != nil:
				errors++
				if !*quiet {
					fmt.Fprintf(out, "error: %v: %s\n", err, text)
				}
			case !ok:
				unmatched++
				if !*quiet {
					fmt.Fprintf(out, "unmatched: %s\n", text)
				}
			default:
				events++
				if !*quiet {
					_ = enc.Encode(ev.ToJSON())
				}
			}
		}
		if err := sc.Err(); err != nil {
			fmt.Fprintln(os.Stderr, "natlog:", err)
			return 1
		}
	}
	fmt.Fprintf(out, "%d lines: %d events, %d unmatched, %d errors\n", total, events, unmatched, errors)
	if unmatched > 0 || errors > 0 {
		return 1
	}
	return 0
}

func cmdVendors(args []string) int {
	fs := flag.NewFlagSet("natlog vendors", flag.ContinueOnError)
	dir := fs.String("grammars-dir", "", "directory of grammars that add to or replace the shipped ones")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	set, err := loadGrammars(*dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "natlog:", err)
		return 1
	}
	for _, n := range set.Names() {
		fmt.Printf("%-18s %s\n", n, set[n].Description)
	}
	return 0
}

func cmdSchema(args []string) int {
	fs := flag.NewFlagSet("natlog schema", flag.ContinueOnError)
	configPath := fs.String("config", "natlog.yml", "configuration file; defaults are used when it does not exist")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		if !os.IsNotExist(err) {
			fmt.Fprintln(os.Stderr, "natlog:", err)
			return 1
		}
		cfg, _ = config.Parse(nil)
	}
	fmt.Print(clickhouse.DDL(cfg.ClickHouse.Database, cfg.ClickHouse.RetentionDays, cfg.ClickHouse.AuditRetentionDays))
	return 0
}

// cmdLookup is the API from the command line, for an operator at a shell.
func cmdLookup(args []string) int {
	fs := flag.NewFlagSet("natlog lookup", flag.ContinueOnError)
	base := fs.String("url", envOr("NATLOG_URL", "http://127.0.0.1:8080"), "natlog API base URL (or NATLOG_URL)")
	token := fs.String("token", os.Getenv("NATLOG_TOKEN"), "bearer token (or NATLOG_TOKEN)")
	ip := fs.String("ip", "", "address to look up")
	port := fs.String("port", "", "external port, for an external lookup")
	at := fs.String("at", "", "time of interest, RFC 3339 or Unix seconds, for an external lookup")
	from := fs.String("from", "", "window start, for a subscriber lookup")
	to := fs.String("to", "", "window end, for a subscriber lookup")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage:\n  natlog lookup external -ip <public ip> [-port n] -at <time>\n  natlog lookup subscriber -ip <subscriber ip> -from <time> -to <time>")
		fs.PrintDefaults()
	}
	if len(args) == 0 {
		fs.Usage()
		return 2
	}
	kind := args[0]
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	q := url.Values{"ip": {*ip}}
	switch kind {
	case "external":
		q.Set("at", *at)
		if *port != "" {
			q.Set("port", *port)
		}
	case "subscriber":
		q.Set("from", *from)
		q.Set("to", *to)
	default:
		fs.Usage()
		return 2
	}
	// The URL is the operator's own natlog, given on the command line.
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(*base, "/")+"/v1/lookups/"+kind+"?"+q.Encode(), nil) //nolint:gosec // operator-supplied base URL is the feature
	if err != nil {
		fmt.Fprintln(os.Stderr, "natlog:", err)
		return 1
	}
	req.Header.Set("Authorization", "Bearer "+*token)
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req) //nolint:gosec // see above
	if err != nil {
		fmt.Fprintln(os.Stderr, "natlog:", err)
		return 1
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var pretty json.RawMessage
	if json.Unmarshal(body, &pretty) == nil {
		b, _ := json.MarshalIndent(pretty, "", "  ")
		body = b
	}
	fmt.Println(string(body))
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
