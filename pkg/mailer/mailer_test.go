package mailer

import (
	"bufio"
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/textproto"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tlalocweb/hulation/config"
)

type smtpCommand struct {
	verb      string
	protected bool
}

type clearSMTPFixture struct {
	listener net.Listener
	done     chan struct{}
	commands chan smtpCommand
	body     chan []byte
	state    chan tls.ConnectionState
	accepted chan struct{}
}

func newClearSMTPFixture(t *testing.T) *clearSMTPFixture {
	return newSMTPFixture(t, nil, false)
}

func newSMTPFixture(t *testing.T, tlsConfig *tls.Config, delayGreeting bool) *clearSMTPFixture {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &clearSMTPFixture{listener: listener, done: make(chan struct{}), commands: make(chan smtpCommand, 32), body: make(chan []byte, 1), state: make(chan tls.ConnectionState, 1), accepted: make(chan struct{})}
	go func() {
		defer close(f.done)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		close(f.accepted)
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		rw := bufio.NewReadWriter(bufio.NewReader(conn), bufio.NewWriter(conn))
		if delayGreeting {
			_, _ = rw.ReadString('\n')
			return
		}
		protected := false
		reply := func(message string) { _, _ = fmt.Fprint(rw, message+"\r\n"); _ = rw.Flush() }
		reply("220 fixture SMTP")
		for {
			line, err := rw.ReadString('\n')
			if err != nil {
				return
			}
			fields := strings.Fields(line)
			if len(fields) == 0 {
				return
			}
			command := strings.ToUpper(fields[0])
			f.commands <- smtpCommand{command, protected}
			switch command {
			case "EHLO", "HELO":
				if tlsConfig != nil && !protected {
					reply("250-fixture\r\n250 STARTTLS")
				} else if protected {
					reply("250-fixture\r\n250 AUTH PLAIN")
				} else {
					reply("250 fixture")
				}
			case "STARTTLS":
				if tlsConfig == nil || protected {
					reply("502 unsupported")
					continue
				}
				reply("220 begin TLS")
				secured := tls.Server(conn, tlsConfig)
				if err := secured.Handshake(); err != nil {
					return
				}
				f.state <- secured.ConnectionState()
				rw = bufio.NewReadWriter(bufio.NewReader(secured), bufio.NewWriter(secured))
				protected = true
			case "MAIL", "RCPT":
				reply("250 accepted")
			case "AUTH":
				reply("235 authenticated")
			case "DATA":
				reply("354 send data")
				body, err := textproto.NewReader(rw.Reader).ReadDotBytes()
				if err != nil {
					return
				}
				f.body <- body
				reply("250 stored")
			case "QUIT":
				reply("221 closing")
				return
			default:
				reply("502 unsupported")
			}
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); <-f.done })
	return f
}

func (f *clearSMTPFixture) configuration(t *testing.T) *config.MailerConfig {
	t.Helper()
	host, port, err := net.SplitHostPort(f.listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	p, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	return &config.MailerConfig{Host: host, Port: p, From: "sender@example.test"}
}

func validMessage() Message {
	return Message{To: []string{"receiver@example.test"}, Subject: "Weekly summary", HTML: "<p>Summary</p>"}
}

func TestSendRejectsInvalidHeadersBeforeDial(t *testing.T) {
	cases := []struct {
		name   string
		change func(*config.MailerConfig, *Message)
	}{
		{"subject CRLF", func(_ *config.MailerConfig, m *Message) { m.Subject = "Summary\r\nBcc: extra@example.test" }},
		{"subject LF", func(_ *config.MailerConfig, m *Message) { m.Subject = "Summary\nBcc: extra@example.test" }},
		{"subject encoded control", func(_ *config.MailerConfig, m *Message) {
			m.Subject = "=?utf-8?Q?Summary=0D=0ABcc=3A_other=40example.test?="
		}},
		{"sender encoded control", func(c *config.MailerConfig, _ *Message) {
			c.From = "=?utf-8?Q?Sender=0D=0ABcc=3A_other=40example.test?= <sender@example.test>"
		}},
		{"subject invalid UTF-8", func(_ *config.MailerConfig, m *Message) { m.Subject = "Summary\xff" }},
		{"subject NUL", func(_ *config.MailerConfig, m *Message) { m.Subject = "Summary\x00" }},
		{"subject control", func(_ *config.MailerConfig, m *Message) { m.Subject = "Summary\x01" }},
		{"sender CRLF", func(c *config.MailerConfig, _ *Message) {
			c.From = "Sender\r\nBcc: extra@example.test <sender@example.test>"
		}},
		{"sender invalid", func(c *config.MailerConfig, _ *Message) { c.From = "not an address" }},
		{"recipient CRLF", func(_ *config.MailerConfig, m *Message) { m.To[0] = "receiver@example.test\r\nBcc: extra@example.test" }},
		{"recipient invalid", func(_ *config.MailerConfig, m *Message) { m.To[0] = "not an address" }},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			f := newClearSMTPFixture(t)
			cfg, msg := f.configuration(t), validMessage()
			test.change(cfg, &msg)
			err := New(cfg).Send(context.Background(), msg)
			if err == nil || !strings.Contains(err.Error(), "invalid message") {
				t.Fatalf("expected header validation error, got %v", err)
			}
			select {
			case command := <-f.commands:
				t.Fatalf("invalid headers reached SMTP: %v", command)
			default:
			}
		})
	}
}

func TestSendRefusesCleartextServer(t *testing.T) {
	f := newClearSMTPFixture(t)
	err := New(f.configuration(t)).Send(context.Background(), validMessage())
	if err == nil || !strings.Contains(strings.ToUpper(err.Error()), "STARTTLS") {
		t.Fatalf("expected mandatory STARTTLS error, got %v", err)
	}
	for {
		select {
		case command := <-f.commands:
			if command.verb == "MAIL" || command.verb == "RCPT" || command.verb == "AUTH" || command.verb == "DATA" {
				t.Fatalf("sensitive command sent without TLS: %v", command)
			}
		default:
			return
		}
	}
}

func TestSendHonorsCanceledContext(t *testing.T) {
	f := newClearSMTPFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := New(f.configuration(t)).Send(ctx, validMessage())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation before SMTP, got %v", err)
	}
	select {
	case command := <-f.commands:
		t.Fatalf("canceled send reached SMTP: %v", command)
	default:
	}
}

func servingFixture(t *testing.T, postQuantum bool, address string) (tls.Certificate, []byte) {
	t.Helper()
	var authority, key crypto.Signer
	var err error
	if postQuantum {
		authority, err = mldsa.GenerateKey(mldsa.MLDSA87())
		if err == nil {
			key, err = mldsa.GenerateKey(mldsa.MLDSA87())
		}
	} else {
		authority, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err == nil {
			key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "SMTP fixture authority"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, authority.Public(), authority)
	if err != nil {
		t.Fatal(err)
	}
	ca, err = x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "SMTP fixture"}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if ip := net.ParseIP(address); ip != nil {
		leaf.IPAddresses = []net.IP{ip}
	} else {
		leaf.DNSNames = []string{address}
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, key.Public(), authority)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der, caDER}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
}

func writeProviderCA(t *testing.T, certificate []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "provider.pem")
	if err := os.WriteFile(path, certificate, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestVerifiedSMTPDelivery(t *testing.T) {
	for _, test := range []struct {
		name        string
		postQuantum bool
		version     uint16
		group       tls.CurveID
	}{
		{"ML-DSA-87 hybrid", true, tls.VersionTLS13, tls.X25519MLKEM768},
		{"external TLS 1.2", false, tls.VersionTLS12, tls.X25519},
	} {
		t.Run(test.name, func(t *testing.T) {
			certificate, ca := servingFixture(t, test.postQuantum, "127.0.0.1")
			f := newSMTPFixture(t, &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: test.version, MaxVersion: test.version, CurvePreferences: []tls.CurveID{test.group}}, false)
			cfg := f.configuration(t)
			cfg.CAFile = writeProviderCA(t, ca)
			cfg.Username, cfg.Password = "fixture-user", "fixture-password"
			cfg.From = "Résumé Reports <sender@example.test>"
			msg := Message{To: []string{"Reader <receiver@example.test>"}, Subject: "Résumé — weekly report", HTML: "<p>Résumé — ✓</p>"}
			if err := New(cfg).Send(context.Background(), msg); err != nil {
				t.Fatal(err)
			}
			state := <-f.state
			if state.Version != test.version || state.CurveID != test.group {
				t.Fatalf("wrong negotiated protocol/group: %x %v", state.Version, state.CurveID)
			}
			wire := <-f.body
			parsed, err := mail.ReadMessage(bytes.NewReader(wire))
			if err != nil {
				t.Fatal(err)
			}
			subject, err := new(mime.WordDecoder).DecodeHeader(parsed.Header.Get("Subject"))
			if err != nil || subject != msg.Subject {
				t.Fatalf("subject round trip: %q %v", subject, err)
			}
			sender, err := mail.ParseAddress(parsed.Header.Get("From"))
			if err != nil || sender.Address != "sender@example.test" || sender.Name != "Résumé Reports" {
				t.Fatalf("sender round trip: %v %v", sender, err)
			}
			recipients, err := mail.ParseAddressList(parsed.Header.Get("To"))
			if err != nil || len(recipients) != 1 || recipients[0].Address != "receiver@example.test" {
				t.Fatalf("recipient round trip: %v %v", recipients, err)
			}
			if parsed.Header.Get("Content-Transfer-Encoding") != "quoted-printable" {
				t.Fatal("missing MIME encoding")
			}
			body, err := io.ReadAll(quotedprintable.NewReader(parsed.Body))
			if err != nil || string(body) != msg.HTML+"\n" {
				t.Fatalf("body round trip: %q %v", body, err)
			}
			for len(f.commands) > 0 {
				command := <-f.commands
				if (command.verb == "AUTH" || command.verb == "MAIL" || command.verb == "RCPT" || command.verb == "DATA") && !command.protected {
					t.Fatalf("unprotected SMTP command: %s", command.verb)
				}
			}
		})
	}
}

func TestSMTPRejectsUntrustedOrWrongHostCertificate(t *testing.T) {
	for _, wrongName := range []bool{false, true} {
		name := "untrusted authority"
		address := "127.0.0.1"
		if wrongName {
			name = "wrong hostname"
			address = "other.example.test"
		}
		t.Run(name, func(t *testing.T) {
			certificate, ca := servingFixture(t, true, address)
			f := newSMTPFixture(t, &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS13, CurvePreferences: []tls.CurveID{tls.X25519MLKEM768}}, false)
			cfg := f.configuration(t)
			cfg.Username, cfg.Password = "fixture-user", "fixture-password"
			if wrongName {
				cfg.CAFile = writeProviderCA(t, ca)
			}
			err := New(cfg).Send(context.Background(), validMessage())
			if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
				t.Fatalf("certificate accepted: %v", err)
			}
			for len(f.commands) > 0 {
				c := <-f.commands
				if c.verb == "AUTH" || c.verb == "MAIL" || c.verb == "RCPT" || c.verb == "DATA" {
					t.Fatalf("sensitive command after failed verification: %s", c.verb)
				}
			}
		})
	}
}

func TestSMTPCancellationInterruptsGreeting(t *testing.T) {
	f := newSMTPFixture(t, nil, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	cfg := f.configuration(t)
	go func() { result <- New(cfg).Send(ctx, validMessage()) }()
	select {
	case <-f.accepted:
	case <-time.After(2 * time.Second):
		t.Fatal("connection did not reach fixture")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SMTP ignored cancellation")
	}
}

func TestSMTPRejectsInvalidAuthorityBeforeDial(t *testing.T) {
	f := newClearSMTPFixture(t)
	cfg := f.configuration(t)
	cfg.CAFile = writeProviderCA(t, []byte("not a certificate"))
	if err := New(cfg).Send(context.Background(), validMessage()); err == nil {
		t.Fatal("invalid CA accepted")
	}
	select {
	case c := <-f.commands:
		t.Fatalf("invalid authority reached SMTP: %v", c)
	default:
	}
}

func TestSenderRetainsValidatedProviderConfiguration(t *testing.T) {
	certificate, ca := servingFixture(t, true, "127.0.0.1")
	f := newSMTPFixture(t, &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS13, CurvePreferences: []tls.CurveID{tls.X25519MLKEM768}}, false)
	cfg := f.configuration(t)
	cfg.CAFile = writeProviderCA(t, ca)
	sender := New(cfg)
	cfg.From = "Injected\r\nBcc: extra@example.test"
	cfg.CAFile = ""
	if err := sender.Send(context.Background(), validMessage()); err != nil {
		t.Fatal(err)
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(<-f.body))
	if err != nil {
		t.Fatal(err)
	}
	address, err := mail.ParseAddress(parsed.Header.Get("From"))
	if err != nil || address.Address != "sender@example.test" {
		t.Fatalf("configuration changed during delivery: %v %v", address, err)
	}
	if parsed.Header.Get("Bcc") != "" {
		t.Fatal("configuration mutation injected a header")
	}
}
