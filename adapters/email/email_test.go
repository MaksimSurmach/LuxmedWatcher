package email

import (
	"bufio"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
)

func TestSMTPRequiresFinalAcknowledgement(t *testing.T) {
	server := httptest.NewTLSServer(nil)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	server.Close()
	for _, tc := range []struct {
		recipient, ack string
		want           delivery.Outcome
	}{
		{"451 temporary failure", "", delivery.ProvenUnsent},
		{"550 unknown mailbox", "", delivery.Rejected},
		{"250 recipient", "", delivery.Unknown},
		{"250 recipient", "250 ok", delivery.Accepted},
		{"250 recipient", "451 temporary failure", delivery.ProvenUnsent},
		{"250 recipient", "550 permanent failure", delivery.Rejected},
	} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		s, err := New(Config{Server: l.Addr().String(), From: "watcher@example.org"}, "target@example.org")
		if err != nil {
			t.Fatal(err)
		}
		s.(*sender).tlsConfig.RootCAs = roots
		done := make(chan struct{})
		go func() {
			defer close(done)
			conn, err := l.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(3 * time.Second))
			fmt.Fprintf(conn, "220 ready\r\n")
			rd := bufio.NewReader(conn)
			read := func(prefix string) {
				line, _ := rd.ReadString('\n')
				if !strings.HasPrefix(line, prefix) {
					t.Errorf("want %q got %q", prefix, line)
				}
			}
			read("EHLO")
			fmt.Fprintf(conn, "250-Hello\r\n250 STARTTLS\r\n")
			read("STARTTLS")
			fmt.Fprintf(conn, "220 Ready\r\n")
			conn = tls.Server(conn, server.TLS)
			rd = bufio.NewReader(conn)
			read("EHLO")
			fmt.Fprintf(conn, "250 Hello\r\n")
			read("MAIL FROM:")
			fmt.Fprintf(conn, "250 sender\r\n")
			read("RCPT TO:")
			fmt.Fprintf(conn, "%s\r\n", tc.recipient)
			if !strings.HasPrefix(tc.recipient, "250") {
				return
			}
			read("DATA")
			fmt.Fprintf(conn, "354 Go\r\n")
			for {
				line, err := rd.ReadString('\n')
				if err != nil {
					t.Error(err)
					return
				}
				if line == ".\r\n" {
					break
				}
			}
			if tc.ack != "" {
				fmt.Fprintf(conn, "%s\r\n", tc.ack)
			}
		}()
		got := s.Deliver(t.Context(), delivery.Destination{}, delivery.Message{})
		<-done
		if got.Outcome != tc.want || tc.want == delivery.ProvenUnsent && got.RetryAfter <= 0 {
			t.Fatalf("recipient %q ack %q got %+v, want %s", tc.recipient, tc.ack, got, tc.want)
		}
	}
}
