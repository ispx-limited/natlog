// Command natlog collects carrier-grade NAT translation logs from any
// vendor, stores them in ClickHouse and answers which subscriber held a
// public address and port at a time.
package main

import (
	"fmt"
	"io"
	"os"
)

// version is set at build time via -ldflags "-X main.version=...".
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		usage(os.Stderr)
		return 2
	}
	switch args[0] {
	case "run":
		return cmdRun(args[1:])
	case "test":
		return cmdTest(args[1:])
	case "schema":
		return cmdSchema(args[1:])
	case "lookup":
		return cmdLookup(args[1:])
	case "vendors":
		return cmdVendors(args[1:])
	case "version":
		fmt.Println("natlog", version)
		return 0
	case "help", "-h", "--help":
		usage(os.Stdout)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "natlog: unknown command %q\n\n", args[0])
		usage(os.Stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `Usage: natlog <command> [flags]

Commands:
  run      collect, store and serve lookups from a configuration file
  test     replay a log file through a vendor grammar and print the events
  vendors  list the vendor grammars natlog knows
  schema   print the ClickHouse statements run would apply
  lookup   ask a running natlog who held an address and port at a time
  version  print the version

Run "natlog <command> -h" for command flags.
`)
}
