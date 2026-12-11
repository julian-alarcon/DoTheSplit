package server_test

import (
	"bufio"
	"context"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// fakeMail is one message accepted by fakeSMTP.
type fakeMail struct {
	From string
	To   []string
	Data string
}

// fakeSMTP is a tiny in-process SMTP server speaking just enough of the
// protocol for net/smtp (greeting, EHLO/HELO, MAIL, RCPT, DATA, NOOP, RSET,
// QUIT). With reject set, MAIL FROM gets a permanent 5xx.
type fakeSMTP struct {
	ln     net.Listener
	Host   string
	Port   int
	reject atomic.Bool

	mu   sync.Mutex
	msgs []fakeMail
}

func startFakeSMTP(t *testing.T) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	addr := ln.Addr().(*net.TCPAddr)
	f := &fakeSMTP{ln: ln, Host: "127.0.0.1", Port: addr.Port}
	go f.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return f
}

// setReject toggles the 5xx rejection mode.
func (f *fakeSMTP) setReject(v bool) { f.reject.Store(v) }

// messages returns a copy of every accepted message.
func (f *fakeSMTP) messages() []fakeMail {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeMail(nil), f.msgs...)
}

func (f *fakeSMTP) serve() {
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.handle(conn)
	}
}

func (f *fakeSMTP) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	reply := func(s string) bool {
		_, err := conn.Write([]byte(s + "\r\n"))
		return err == nil
	}
	if !reply("220 fake.test ESMTP") {
		return
	}
	var cur fakeMail
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		verb := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(verb, "EHLO"), strings.HasPrefix(verb, "HELO"):
			reply("250 fake.test")
		case strings.HasPrefix(verb, "MAIL FROM:"):
			if f.reject.Load() {
				reply("550 5.7.1 sender rejected")
				continue
			}
			cur = fakeMail{From: strings.Trim(line[len("MAIL FROM:"):], "<> ")}
			reply("250 OK")
		case strings.HasPrefix(verb, "RCPT TO:"):
			cur.To = append(cur.To, strings.Trim(line[len("RCPT TO:"):], "<> "))
			reply("250 OK")
		case verb == "DATA":
			reply("354 end with <CRLF>.<CRLF>")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(l)
			}
			cur.Data = b.String()
			f.mu.Lock()
			f.msgs = append(f.msgs, cur)
			f.mu.Unlock()
			cur = fakeMail{}
			reply("250 OK queued")
		case verb == "NOOP", verb == "RSET":
			reply("250 OK")
		case verb == "QUIT":
			reply("221 bye")
			return
		default:
			reply("502 command not implemented")
		}
	}
}

// configureFakeSMTP points the instance's SMTP config at f.
func configureFakeSMTP(t *testing.T, ts *testStack, f *fakeSMTP) {
	t.Helper()
	if err := ts.raw().SeedSMTPConfigAt(context.Background(), f.Host, f.Port); err != nil {
		t.Fatalf("ts.raw(...).SeedSMTPConfigAt: %v", err)
	}
}

// closedPort returns a localhost port with nothing listening on it.
func closedPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatalf("ln.Close(): %v", err)
	}
	return port
}
