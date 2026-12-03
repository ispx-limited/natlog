package main

import (
	"github.com/ispx-limited/natlog/internal/grammar"
	"github.com/ispx-limited/natlog/internal/syslog"
)

func grammarLine(m syslog.Message) grammar.Line {
	return grammar.Line{Text: m.Text, Time: m.Time, Host: m.Host, Program: m.Program}
}
