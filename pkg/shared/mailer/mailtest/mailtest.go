// Package mailtest is an SMTP server for tests: TLS is real, so a test sends
// through mailer.Send and not beside it.
package mailtest

import (
	"bufio"
	"crypto/tls"
	"encoding/base64"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cto-up/core-lib/pkg/shared/config"
	"github.com/cto-up/core-lib/pkg/shared/mailer"
)

// Message is one email the server took.
type Message struct {
	From string
	To   []string
	Data string
}

// Server takes mail from one login. Its Account is complete: change a field to
// test a wrong one.
type Server struct {
	Account mailer.Account

	mu       sync.Mutex
	messages []Message
	refuse   map[string]string
	cert     tls.Certificate
	implicit bool
}

// New starts a server that asks for STARTTLS, or speaks TLS from the first
// byte when implicitTLS. Not for parallel tests: it changes the configuration.
func New(t *testing.T, from string, implicitTLS bool) *Server {
	t.Helper()
	s := &Server{refuse: map[string]string{}, implicit: implicitTLS, cert: certificate(t)}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()

	before := config.Current()
	next := before
	next.Network.AllowPrivateMailHosts = true
	config.Set(next)
	t.Cleanup(func() { config.Set(before) })

	s.Account = mailer.Account{
		Host: "localhost", Port: ln.Addr().(*net.TCPAddr).Port, Username: "user", Password: "secret",
		From: from, ImplicitTLS: implicitTLS, Ref: "connection-1",
	}
	return s
}

// AsPlatform makes this server the platform relay (SMTP_*).
func (s *Server) AsPlatform(t *testing.T) {
	t.Helper()
	before := config.Current()
	next := before
	next.SMTP = config.SMTP{Host: s.Account.Host, Port: portString(s.Account.Port), Username: s.Account.Username, Password: s.Account.Password}
	next.Email.SystemFrom = s.Account.From
	config.Set(next)
	t.Cleanup(func() { config.Set(before) })
}

// Refuse answers a command that starts with prefix ("RCPT TO:<x@y.z>", "AUTH",
// "DATA") with line, e.g. "550 no such user". An empty line takes it back.
func (s *Server) Refuse(prefix, line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if line == "" {
		delete(s.refuse, strings.ToUpper(prefix))
		return
	}
	s.refuse[strings.ToUpper(prefix)] = line
}

// Messages is what was taken so far, oldest first.
func (s *Server) Messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Message(nil), s.messages...)
}

func (s *Server) refusal(line string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for prefix, answer := range s.refuse {
		if strings.HasPrefix(strings.ToUpper(line), prefix) {
			return answer
		}
	}
	return ""
}

func (s *Server) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	config := &tls.Config{Certificates: []tls.Certificate{s.cert}, MinVersion: tls.VersionTLS12}
	secure := s.implicit
	if secure {
		conn = tls.Server(conn, config)
	}
	r := bufio.NewReader(conn)
	say := func(line string) { _, _ = conn.Write([]byte(line + "\r\n")) }
	say("220 mailtest ESMTP")
	signedIn := false
	var m Message
	for {
		raw, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line := strings.TrimSpace(raw)
		if no := s.refusal(line); no != "" {
			say(no)
			continue
		}
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
			say("250-mailtest")
			if secure {
				say("250 AUTH PLAIN LOGIN XOAUTH2")
			} else {
				say("250 STARTTLS")
			}
		case upper == "STARTTLS":
			say("220 go ahead")
			conn = tls.Server(conn, config)
			r, secure = bufio.NewReader(conn), true
		case strings.HasPrefix(upper, "AUTH PLAIN "):
			given, _ := base64.StdEncoding.DecodeString(line[len("AUTH PLAIN "):])
			signedIn = string(given) == "\x00"+s.Account.Username+"\x00"+s.Account.Password
			if signedIn {
				say("235 welcome")
			} else {
				say("535 5.7.8 bad credentials")
			}
		case strings.HasPrefix(upper, "AUTH XOAUTH2 "):
			given, _ := base64.StdEncoding.DecodeString(line[len("AUTH XOAUTH2 "):])
			_, want, _ := mailer.XOAuth2{Username: s.Account.Username, AccessToken: s.Account.AccessToken}.Start()
			signedIn = s.Account.AccessToken != "" && string(given) == string(want)
			if signedIn {
				say("235 welcome")
				continue
			}
			// What Gmail does: the reason first, the refusal once it is answered.
			say("334 " + base64.StdEncoding.EncodeToString([]byte(`{"status":"400"}`)))
			if _, err := r.ReadString('\n'); err != nil {
				return
			}
			say("535 5.7.8 bad token")
		case !signedIn && (strings.HasPrefix(upper, "MAIL") || strings.HasPrefix(upper, "RCPT")):
			say("530 5.7.0 sign in first")
		case strings.HasPrefix(upper, "MAIL FROM:"):
			m = Message{From: address(line)}
			say("250 ok")
		case strings.HasPrefix(upper, "RCPT TO:"):
			m.To = append(m.To, address(line))
			say("250 ok")
		case upper == "DATA":
			say("354 go ahead")
			var data strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				data.WriteString(strings.TrimPrefix(l, "."))
			}
			m.Data = data.String()
			s.mu.Lock()
			s.messages = append(s.messages, m)
			s.mu.Unlock()
			say("250 taken")
		case upper == "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

func address(line string) string {
	_, rest, _ := strings.Cut(line, "<")
	addr, _, _ := strings.Cut(rest, ">")
	return addr
}
