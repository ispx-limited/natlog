// Package syslog receives log lines over UDP and TCP and splits the syslog
// header from the message. It understands the two framings devices use
// (RFC 3164, the BSD format with a month-day-time stamp, and RFC 5424 with
// a version and an RFC 3339 time), and over TCP both newline-delimited and
// octet-counted streams. A line with no recognisable header is passed on
// whole, timestamped by the receiver, because a CGNAT box sending raw
// lines is still a CGNAT box worth logging.
package syslog

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Message is one received line, header fields separated from the text.
type Message struct {
	// Time is the header's timestamp, or the receive time when the header
	// had none or could not be read.
	Time time.Time
	// Host is the header's hostname, or the sender's address when absent.
	Host string
	// Program is the RFC 3164 tag without its pid, or the RFC 5424
	// app-name. Empty when the header had none.
	Program string
	// Text is the message after the header.
	Text string
	// Source is the sender's address.
	Source net.Addr
}

// Handler receives each message. It is called from several goroutines at
// once and must not keep the Message's Text past the call unless it copies.
type Handler func(Message)

// Server listens on one address over UDP, TCP or both.
type Server struct {
	Addr    string
	UDP     bool
	TCP     bool
	Handler Handler
	// Readers is the number of goroutines reading the UDP socket. One is
	// enough for tens of thousands of lines a second; more spreads the
	// parsing when a single device logs faster than one core can take.
	Readers int
	// MaxLine bounds a TCP frame. Longer frames are dropped and counted.
	MaxLine int
	// Now is the clock, for tests.
	Now func() time.Time

	// Counters read by the metrics endpoint.
	Received  func(n int)
	Dropped   func(reason string)
	Connected func(delta int)

	mu    sync.Mutex
	udp   *net.UDPConn
	tcp   net.Listener
	conns map[net.Conn]struct{}
}

// Run listens until ctx is done. It returns the first error from binding;
// read errors after that are counted and survived.
func (s *Server) Run(ctx context.Context) error {
	if !s.UDP && !s.TCP {
		return errors.New("syslog: neither udp nor tcp enabled")
	}
	if s.Readers <= 0 {
		s.Readers = 1
	}
	if s.MaxLine <= 0 {
		s.MaxLine = 64 * 1024
	}
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.Received == nil {
		s.Received = func(int) {}
	}
	if s.Dropped == nil {
		s.Dropped = func(string) {}
	}
	if s.Connected == nil {
		s.Connected = func(int) {}
	}
	s.conns = map[net.Conn]struct{}{}

	var wg sync.WaitGroup
	if s.UDP {
		addr, err := net.ResolveUDPAddr("udp", s.Addr)
		if err != nil {
			return fmt.Errorf("syslog udp %s: %w", s.Addr, err)
		}
		conn, err := net.ListenUDP("udp", addr)
		if err != nil {
			return fmt.Errorf("syslog udp %s: %w", s.Addr, err)
		}
		// A burst from a BNG reboot arrives faster than any parser; the
		// socket buffer is the only slack before the kernel drops.
		_ = conn.SetReadBuffer(8 << 20)
		s.udp = conn
		for i := 0; i < s.Readers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.readUDP(conn)
			}()
		}
	}
	if s.TCP {
		ln, err := net.Listen("tcp", s.Addr)
		if err != nil {
			if s.udp != nil {
				_ = s.udp.Close()
			}
			return fmt.Errorf("syslog tcp %s: %w", s.Addr, err)
		}
		s.tcp = ln
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.acceptTCP(ln)
		}()
	}

	<-ctx.Done()
	if s.udp != nil {
		_ = s.udp.Close()
	}
	if s.tcp != nil {
		_ = s.tcp.Close()
	}
	s.mu.Lock()
	for c := range s.conns {
		_ = c.Close()
	}
	s.mu.Unlock()
	wg.Wait()
	return nil
}

func (s *Server) readUDP(conn *net.UDPConn) {
	buf := make([]byte, 65536)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			s.Dropped("udp_read_error")
			continue
		}
		s.Received(1)
		s.deliver(buf[:n], src)
	}
}

func (s *Server) acceptTCP(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		s.mu.Lock()
		s.conns[c] = struct{}{}
		s.mu.Unlock()
		s.Connected(1)
		go func() {
			defer func() {
				s.mu.Lock()
				delete(s.conns, c)
				s.mu.Unlock()
				s.Connected(-1)
				_ = c.Close()
			}()
			s.readTCP(c)
		}()
	}
}

// readTCP handles a stream that is either newline-delimited or
// octet-counted (RFC 6587: a decimal length, a space, then that many
// bytes). The two are told apart per frame by the first byte: a digit
// followed by digits and a space is a count, because a syslog line starts
// with '<' and a raw line from a CGNAT box does not start with a number
// and a space.
func (s *Server) readTCP(c net.Conn) {
	r := bufio.NewReaderSize(c, 256*1024)
	src := c.RemoteAddr()
	for {
		b, err := r.Peek(1)
		if err != nil {
			return
		}
		if b[0] >= '0' && b[0] <= '9' {
			if frame, ok, err := s.readOctetCounted(r); err != nil {
				return
			} else if ok {
				s.Received(1)
				s.deliver(frame, src)
				continue
			}
		}
		line, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			s.Dropped("tcp_line_too_long")
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = r.ReadSlice('\n')
			}
			if err != nil {
				return
			}
			continue
		}
		if len(line) > 0 {
			s.Received(1)
			s.deliver(trimEOL(line), src)
		}
		if err != nil {
			return
		}
	}
}

// readOctetCounted reads "<len> <frame>". ok is false, with nothing
// consumed, when what looked like a count is not one.
func (s *Server) readOctetCounted(r *bufio.Reader) ([]byte, bool, error) {
	head, err := r.Peek(12)
	if err != nil && len(head) == 0 {
		return nil, false, err
	}
	i := 0
	for i < len(head) && head[i] >= '0' && head[i] <= '9' {
		i++
	}
	if i == 0 || i >= len(head) || head[i] != ' ' {
		return nil, false, nil
	}
	n, err := strconv.Atoi(string(head[:i]))
	if err != nil || n <= 0 {
		return nil, false, nil
	}
	if n > s.MaxLine {
		s.Dropped("tcp_frame_too_long")
		if _, err := r.Discard(i + 1 + n); err != nil {
			return nil, false, err
		}
		return nil, true, nil
	}
	if _, err := r.Discard(i + 1); err != nil {
		return nil, false, err
	}
	frame := make([]byte, n)
	if _, err := io.ReadFull(r, frame); err != nil {
		return nil, false, err
	}
	return trimEOL(frame), true, nil
}

func trimEOL(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}

func (s *Server) deliver(raw []byte, src net.Addr) {
	m := Parse(string(raw), s.Now())
	m.Source = src
	if m.Host == "" {
		m.Host = hostOf(src)
	}
	s.Handler(m)
}

func hostOf(a net.Addr) string {
	switch t := a.(type) {
	case *net.UDPAddr:
		return t.IP.String()
	case *net.TCPAddr:
		return t.IP.String()
	}
	if a == nil {
		return ""
	}
	h, _, err := net.SplitHostPort(a.String())
	if err != nil {
		return a.String()
	}
	return h
}

// Parse splits a syslog line into header fields and message. now supplies
// the year an RFC 3164 stamp lacks and the time when there is no stamp.
func Parse(line string, now time.Time) Message {
	m := Message{Time: now}
	rest := line
	if strings.HasPrefix(rest, "<") {
		end := strings.IndexByte(rest, '>')
		if end > 0 && end <= 4 {
			if _, err := strconv.Atoi(rest[1:end]); err == nil {
				rest = rest[end+1:]
			}
		}
	}
	if len(rest) > 2 && rest[0] == '1' && rest[1] == ' ' {
		if parse5424(rest[2:], &m) {
			return m
		}
	}
	if parse3164(rest, now, &m) {
		return m
	}
	m.Text = rest
	return m
}

// parse5424 reads "TIMESTAMP HOSTNAME APP-NAME PROCID MSGID SD MSG". Each
// nil field is "-". Structured data is skipped, not parsed, because no
// CGNAT vendor puts translation fields there.
func parse5424(s string, m *Message) bool {
	fields := make([]string, 0, 5)
	rest := s
	for i := 0; i < 5; i++ {
		sp := strings.IndexByte(rest, ' ')
		if sp < 0 {
			return false
		}
		fields = append(fields, rest[:sp])
		rest = rest[sp+1:]
	}
	t, err := time.Parse(time.RFC3339Nano, fields[0])
	if err != nil {
		if fields[0] != "-" {
			return false
		}
	} else {
		m.Time = t
	}
	if fields[1] != "-" {
		m.Host = fields[1]
	}
	if fields[2] != "-" {
		m.Program = fields[2]
	}
	// Structured data: "-" or one or more [..] groups.
	if strings.HasPrefix(rest, "-") {
		rest = rest[1:]
	} else {
		for strings.HasPrefix(rest, "[") {
			end := sdEnd(rest)
			if end < 0 {
				return false
			}
			rest = rest[end+1:]
		}
	}
	rest = strings.TrimPrefix(rest, " ")
	// A UTF-8 BOM marks the message as UTF-8 in RFC 5424.
	rest = strings.TrimPrefix(rest, "\xef\xbb\xbf")
	m.Text = rest
	return true
}

// sdEnd finds the closing bracket of an SD element, skipping escaped
// brackets inside quoted parameter values.
func sdEnd(s string) int {
	inQuote := false
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			inQuote = !inQuote
		case ']':
			if !inQuote {
				return i
			}
		}
	}
	return -1
}

var months = map[string]time.Month{
	"Jan": 1, "Feb": 2, "Mar": 3, "Apr": 4, "May": 5, "Jun": 6,
	"Jul": 7, "Aug": 8, "Sep": 9, "Oct": 10, "Nov": 11, "Dec": 12,
}

// parse3164 reads "Mmm dd hh:mm:ss HOST TAG[pid]: MSG". The stamp has no
// year or zone; it is read in the receiver's zone and the year is now's,
// adjusted when the stamp would otherwise sit far in the future, which is
// what happens for a few hours after new year.
func parse3164(s string, now time.Time, m *Message) bool {
	// "Mmm dd hh:mm:ss " is 16 bytes; the day may be space-padded.
	if len(s) < 16 {
		return false
	}
	mon, ok := months[s[0:3]]
	if !ok || s[3] != ' ' {
		return false
	}
	day := strings.TrimSpace(s[4:6])
	d, err := strconv.Atoi(day)
	if err != nil || d < 1 || d > 31 || s[6] != ' ' {
		return false
	}
	hh, mm, ss := s[7:9], s[10:12], s[13:15]
	if s[9] != ':' || s[12] != ':' || s[15] != ' ' {
		return false
	}
	h, err1 := strconv.Atoi(hh)
	mi, err2 := strconv.Atoi(mm)
	sec, err3 := strconv.Atoi(ss)
	if err1 != nil || err2 != nil || err3 != nil || h > 23 || mi > 59 || sec > 60 {
		return false
	}
	t := time.Date(now.Year(), mon, d, h, mi, sec, 0, now.Location())
	if t.Sub(now) > 48*time.Hour {
		t = t.AddDate(-1, 0, 0)
	}
	m.Time = t
	rest := s[16:]
	// HOST, then TAG[pid]: and the message. A tag ends at ':' or '['; some
	// devices omit the hostname and go straight to a tag, so a first token
	// that ends with ':' is a tag, not a host.
	sp := strings.IndexByte(rest, ' ')
	if sp < 0 {
		m.Text = rest
		return true
	}
	first := rest[:sp]
	if strings.HasSuffix(first, ":") || strings.ContainsRune(first, '[') {
		m.Program, m.Text = splitTag(rest)
		return true
	}
	m.Host = first
	m.Program, m.Text = splitTag(rest[sp+1:])
	return true
}

// splitTag separates "TAG[pid]: msg" or "TAG: msg" from a message that
// has no tag at all. A tag is a short token of letters, digits and a few
// punctuation marks ending in ':' or '[pid]:'; anything else is message.
func splitTag(s string) (program, text string) {
	i := 0
	for i < len(s) && i < 48 {
		c := s[i]
		if c == ':' || c == '[' || c == ' ' {
			break
		}
		tagByte := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '/'
		if !tagByte {
			return "", s
		}
		i++
	}
	if i == 0 || i >= len(s) {
		return "", s
	}
	program = s[:i]
	rest := s[i:]
	if rest[0] == '[' {
		end := strings.IndexByte(rest, ']')
		if end < 0 {
			return "", s
		}
		rest = rest[end+1:]
	}
	if !strings.HasPrefix(rest, ":") {
		return "", s
	}
	return program, strings.TrimPrefix(rest[1:], " ")
}
