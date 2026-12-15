// Package email delivers a private, content-free update over authenticated SMTP.
package email

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
)

type Config struct {
	Server, Username, Password, From string
}

type sender struct {
	Config
	to        string
	tlsConfig *tls.Config
	implicit  bool
}

func mailbox(value string) bool {
	a, err := mail.ParseAddress(value)
	return err == nil && a.Address == value && !strings.ContainsAny(value, "\r\n")
}

// New binds a single pre-verified recipient. The dashboard cannot supply an address.
func New(c Config, to string) (delivery.Sender, error) {
	host, port, err := net.SplitHostPort(c.Server)
	n, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || portErr != nil || n == 0 || host == "" || !mailbox(c.From) || !mailbox(to) || (c.Username == "") != (c.Password == "") {
		return nil, errors.New("invalid SMTP server, credentials or email address")
	}
	return &sender{Config: c, to: to, implicit: n == 465, tlsConfig: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}}, nil
}

// Before the message body is submitted, a temporary SMTP rejection or
// network failure proves that the server did not accept a message.
func beforeData(err error) delivery.Result {
	var reply *textproto.Error
	var netErr net.Error
	if (errors.As(err, &reply) && reply.Code/100 == 4) || errors.As(err, &netErr) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return delivery.Result{Outcome: delivery.ProvenUnsent, RetryAfter: time.Minute}
	}
	return delivery.Result{Outcome: delivery.Rejected}
}

func (s *sender) Deliver(ctx context.Context, _ delivery.Destination, _ delivery.Message) delivery.Result {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.Server)
	if err != nil {
		return delivery.Result{Outcome: delivery.ProvenUnsent}
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	cfg := s.tlsConfig
	line := conn
	if s.implicit {
		line = tls.Client(conn, cfg)
	}
	client, err := smtp.NewClient(line, cfg.ServerName)
	if err != nil {
		return beforeData(err)
	}
	defer client.Close()
	if !s.implicit {
		if err := client.StartTLS(cfg); err != nil {
			return beforeData(err)
		}
	}
	if s.Username != "" {
		if err := client.Auth(smtp.PlainAuth("", s.Username, s.Password, cfg.ServerName)); err != nil {
			return beforeData(err)
		}
	}
	if err := client.Mail(s.From); err != nil {
		return beforeData(err)
	}
	if err := client.Rcpt(s.to); err != nil {
		return beforeData(err)
	}
	data, err := client.Data()
	if err != nil {
		return beforeData(err)
	}
	body := "From: " + s.From + "\r\nTo: " + s.to + "\r\nDate: " + time.Now().UTC().Format(time.RFC1123Z) + "\r\nSubject: Watcher update\r\n\r\nOpen Watcher to view your update.\r\n"
	if _, err = data.Write([]byte(body)); err != nil {
		return delivery.Result{Outcome: delivery.Unknown}
	}
	// Only an explicit negative reply to the end of DATA proves rejection.
	// A lost acknowledgement could mean that the server accepted the mail.
	if err := data.Close(); err != nil {
		if reply, ok := errors.AsType[*textproto.Error](err); ok {
			switch reply.Code / 100 {
			case 4:
				return delivery.Result{Outcome: delivery.ProvenUnsent, RetryAfter: time.Minute}
			case 5:
				return delivery.Result{Outcome: delivery.Rejected}
			}
		}
		return delivery.Result{Outcome: delivery.Unknown}
	}
	return delivery.Result{Outcome: delivery.Accepted}
}
