// Package mailer sends scheduled-report email over verified SMTP STARTTLS.
package mailer

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/tlalocweb/hulation/config"
)

var (
	// ErrNotConfigured reports an absent or incomplete provider configuration.
	ErrNotConfigured = errors.New("mailer: SMTP not configured")
	// ErrInvalidMessage reports invalid headers or recipient addresses.
	ErrInvalidMessage = errors.New("mailer: invalid message")
)

const smtpTimeout = 30 * time.Second

// Mailer uses a fixed configuration for a single SMTP provider.
type Mailer struct {
	cfg *config.MailerConfig
}

// New copies the provider settings for concurrent deliveries.
func New(cfg *config.MailerConfig) *Mailer {
	if cfg == nil {
		return &Mailer{}
	}
	snapshot := *cfg
	return &Mailer{cfg: &snapshot}
}

// Message contains plain UTF-8 headers and HTML from a trusted template.
type Message struct {
	To      []string
	Subject string
	HTML    string
}

type preparedMessage struct {
	from string
	to   []string
	data []byte
}

// Send validates the message before connecting. Credentials and message data
// are sent only after the provider's certificate and STARTTLS handshake verify.
func (m *Mailer) Send(ctx context.Context, msg Message) error {
	if m == nil || !m.cfg.Configured() {
		return ErrNotConfigured
	}
	if ctx == nil {
		return errors.New("mailer: context required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	prepared, err := prepareMessage(m.cfg.From, msg)
	if err != nil {
		return err
	}
	addr := net.JoinHostPort(m.cfg.Host, strconv.Itoa(m.cfg.Port))
	// External SMTP retains standard PKI interoperability and the Go
	// provider's hybrid-capable defaults.
	tlsConfig := &tls.Config{ServerName: m.cfg.Host, MinVersion: tls.VersionTLS12}
	if m.cfg.CAFile != "" {
		certificates, err := os.ReadFile(m.cfg.CAFile)
		if err != nil {
			return fmt.Errorf("mailer: read provider CA: %w", err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(certificates) {
			return errors.New("mailer: provider CA file contains no certificates")
		}
		tlsConfig.RootCAs = roots
	}
	return sendSTARTTLS(ctx, addr, m.cfg, prepared, tlsConfig)
}

func sendSTARTTLS(ctx context.Context, addr string, cfg *config.MailerConfig, msg preparedMessage, tlsConfig *tls.Config) (err error) {
	conn, err := (&net.Dialer{Timeout: smtpTimeout}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("mailer: dial: %w", err)
	}
	defer conn.Close()
	deadline := time.Now().Add(smtpTimeout)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return fmt.Errorf("mailer: deadline: %w", err)
	}
	stopCancellation := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopCancellation()
	defer func() {
		if err != nil && ctx.Err() != nil {
			err = fmt.Errorf("mailer: SMTP: %w", ctx.Err())
		}
	}()
	client, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		return fmt.Errorf("mailer: greeting: %w", err)
	}
	defer client.Close()
	if err := client.Hello("localhost"); err != nil {
		return fmt.Errorf("mailer: ehlo: %w", err)
	}
	if ok, _ := client.Extension("STARTTLS"); !ok {
		return errors.New("mailer: provider must support STARTTLS")
	}
	if err := client.StartTLS(tlsConfig); err != nil {
		return fmt.Errorf("mailer: STARTTLS: %w", err)
	}
	if cfg.Username != "" {
		if err := client.Auth(smtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host)); err != nil {
			return fmt.Errorf("mailer: auth: %w", err)
		}
	}
	if err := client.Mail(msg.from); err != nil {
		return fmt.Errorf("mailer: mail from: %w", err)
	}
	for _, recipient := range msg.to {
		if err := client.Rcpt(recipient); err != nil {
			return fmt.Errorf("mailer: recipient: %w", err)
		}
	}
	writer, err := client.Data()
	if err != nil {
		return fmt.Errorf("mailer: data: %w", err)
	}
	if _, err := writer.Write(msg.data); err != nil {
		_ = writer.Close()
		return fmt.Errorf("mailer: write: %w", err)
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("mailer: close data: %w", err)
	}
	return client.Quit()
}

func validHeader(value string) bool {
	if !utf8.ValidString(value) {
		return false
	}
	return !strings.ContainsFunc(value, unicode.IsControl)
}

func parseAddress(value string) (*mail.Address, error) {
	if !validHeader(value) {
		return nil, ErrInvalidMessage
	}
	address, err := mail.ParseAddress(value)
	if err != nil || !validHeader(address.Name) || !validHeader(address.Address) {
		return nil, ErrInvalidMessage
	}
	return address, nil
}

func prepareMessage(from string, msg Message) (preparedMessage, error) {
	var prepared preparedMessage
	sender, err := parseAddress(from)
	if err != nil {
		return prepared, fmt.Errorf("%w: sender address", ErrInvalidMessage)
	}
	if !validHeader(msg.Subject) {
		return prepared, fmt.Errorf("%w: subject", ErrInvalidMessage)
	}
	decodedSubject, err := new(mime.WordDecoder).DecodeHeader(msg.Subject)
	if err != nil || !validHeader(decodedSubject) {
		return prepared, fmt.Errorf("%w: subject", ErrInvalidMessage)
	}
	if len(msg.To) == 0 {
		return prepared, fmt.Errorf("%w: no recipients", ErrInvalidMessage)
	}
	prepared.from = sender.Address
	headerRecipients := make([]string, 0, len(msg.To))
	for _, value := range msg.To {
		recipient, err := parseAddress(value)
		if err != nil {
			return preparedMessage{}, fmt.Errorf("%w: recipient address", ErrInvalidMessage)
		}
		prepared.to = append(prepared.to, recipient.Address)
		headerRecipients = append(headerRecipients, recipient.String())
	}
	var raw bytes.Buffer
	fmt.Fprintf(&raw, "From: %s\r\nTo: %s\r\nSubject: %s\r\n", sender.String(), strings.Join(headerRecipients, ", "), mime.QEncoding.Encode("utf-8", msg.Subject))
	raw.WriteString("MIME-Version: 1.0\r\nContent-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	body := quotedprintable.NewWriter(&raw)
	if _, err := body.Write([]byte(msg.HTML)); err != nil {
		return preparedMessage{}, fmt.Errorf("mailer: MIME body: %w", err)
	}
	if err := body.Close(); err != nil {
		return preparedMessage{}, fmt.Errorf("mailer: MIME body: %w", err)
	}
	prepared.data = raw.Bytes()
	return prepared, nil
}
