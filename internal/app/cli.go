package app

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"

	"github.com/maksimsurmach/luxmed-watcher/internal/core"
	"github.com/maksimsurmach/luxmed-watcher/internal/miniapp"
	"github.com/maksimsurmach/luxmed-watcher/internal/security"
	"github.com/maksimsurmach/luxmed-watcher/internal/webauth"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/portal"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

// Personal CLI commands always act as this dedicated local identity. The
// request never chooses an issuer, subject or owner.
const (
	cliIssuer  = webauth.LocalIssuer
	cliSubject = webauth.LocalSubject

	cliMaxRequest = 64 << 10
	cliDeadline   = 3 * time.Minute
)

type cliRequest struct {
	Args []string        `json:"args"`
	Body json.RawMessage `json:"body,omitempty"`
}

type cliResponse struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	Data  any    `json:"data,omitempty"`
}

// cliError carries a message that is safe to show the local operator.
type cliError string

func (e cliError) Error() string { return string(e) }

// serveCLI binds the private socket before returning, then serves on a
// worker that stops and drains its connections when ctx is cancelled. It
// uses the engine owned by the caller and never opens another one.
func (srv cliServer) serve(ctx context.Context, workers *sync.WaitGroup) error {
	ln, err := security.ListenCLI()
	if err != nil {
		return fmt.Errorf("listen for local CLI: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	workers.Go(func() {
		var conns sync.WaitGroup
		defer conns.Wait()
		defer stop()
		defer ln.Close()
		for {
			conn, err := ln.Accept()
			if err != nil {
				if ctx.Err() == nil {
					slog.Error("private CLI stopped", "error", err)
				}
				return
			}
			conns.Go(func() { srv.handle(ctx, conn) })
		}
	})
	return nil
}

type cliServer struct {
	facade        *core.Engine
	modes         *interfaces
	notifications miniapp.Notifications
	resolve       func(context.Context, string, string) (model.User, error)
}

func (s cliServer) handle(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	ctx, cancel := context.WithTimeout(ctx, cliDeadline)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(cliDeadline))
	var req cliRequest
	var resp cliResponse
	if err := json.NewDecoder(io.LimitReader(conn, cliMaxRequest)).Decode(&req); err != nil {
		resp.Error = "invalid request"
	} else if data, err := s.run(ctx, req); err != nil {
		resp.Error = publicError(err)
	} else {
		resp.OK, resp.Data = true, data
	}
	_ = json.NewEncoder(conn).Encode(resp)
}

func (s cliServer) run(ctx context.Context, req cliRequest) (any, error) {
	a := req.Args
	if len(a) == 0 {
		return nil, cliError("missing command")
	}
	switch a[0] {
	case "status":
		return s.modes.Status(), nil
	case "web", "mini", "telegram":
		a = append([]string{"mode"}, a...)
		fallthrough
	case "mode":
		if len(a) != 3 {
			return nil, cliError("usage: mode web|mini|telegram on|off")
		}
		on, err := onOff(a[2])
		if err == nil {
			err = s.modes.Set(a[1], on)
		}
		if err != nil {
			return nil, operatorError(err)
		}
		slog.Info("interface setting changed", "source", "cli", "interface", a[1], "enabled", on)
		return s.modes.Status(), nil
	case "code", "enroll", "login":
		if len(a) != 1 {
			return nil, cliError("usage: login")
		}
		code, err := s.modes.LoginCode()
		if err != nil {
			return nil, operatorError(err)
		}
		return map[string]string{"code": code}, nil
	}
	if s.facade == nil {
		return nil, cliError("engine unavailable")
	}
	sess, err := s.facade.Session(ctx, cliIssuer, cliSubject)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, cliError("local owner is not enrolled or is inactive")
	}
	if a[0] == "channels" && len(a) > 1 {
		id := webauth.Identity{Issuer: cliIssuer, Subject: cliSubject}
		switch a[1] {
		case "available":
			return listResult(s.notifications.Available(id), nil)
		case "connect", "disconnect":
			if len(a) != 3 {
				return nil, cliError("use channels connect NAME or channels disconnect ID")
			}
			user, err := s.resolve(ctx, id.Issuer, id.Subject)
			if err != nil {
				return nil, watches.ErrForbidden
			}
			if a[1] == "connect" {
				return s.notifications.Connect(ctx, user.ID, id, a[2], nil)
			}
			n, err := ids(a[2:], 1)
			if err != nil {
				return nil, err
			}
			return nil, s.notifications.Disconnect(ctx, user.ID, n[0])
		}
	}
	return personal(ctx, sess, a, req.Body)
}

// A read returning zero rows is still a JSON list, never a command acknowledgement.
func listResult[T any](items []T, err error) ([]T, error) {
	if items == nil {
		items = []T{}
	}
	return items, err
}

func personal(ctx context.Context, s *core.Session, a []string, body json.RawMessage) (any, error) {
	sub := ""
	if len(a) > 1 {
		sub = a[1]
	}
	switch a[0] + " " + sub {
	case "watches list":
		return listResult(s.Watches(ctx))
	case "watches show":
		n, err := ids(a[2:], 1)
		if err != nil {
			return nil, err
		}
		return s.Watch(ctx, n[0])
	case "watches create", "watches edit":
		var input struct {
			model.Watch
			DoctorRules *model.DoctorRules
		}
		if err := decodeBody(body, &input); err != nil {
			return nil, err
		}
		w := input.Watch
		if w.AutoBook {
			return nil, cliError("save filters with AutoBook off, then use watches autobook ID VERSION on --consent")
		}
		if input.DoctorRules != nil {
			w.DoctorRules = *input.DoctorRules
		}
		if sub == "create" {
			if len(a) != 2 {
				return nil, cliError("use watches create with JSON on stdin")
			}
			id, err := s.CreateWatch(ctx, w)
			return map[string]int64{"id": id}, err
		}
		n, err := ids(a[2:], 2)
		if err != nil {
			return nil, err
		}
		w.ID, w.ConfigVersion = n[0], n[1]
		previous, err := s.Watch(ctx, w.ID)
		if err != nil {
			return nil, err
		}
		if err := watches.CheckEdit(previous, w.ConfigVersion, input.DoctorRules); err != nil {
			return nil, err
		}
		return nil, s.UpdateFilters(ctx, w)
	case "watches pause", "watches resume", "watches delete":
		n, err := ids(a[2:], 2)
		if err != nil {
			return nil, err
		}
		status := map[string]model.WatchStatus{"pause": model.WatchStatusPaused, "resume": model.WatchStatusActive, "delete": model.WatchStatusDeleted}[sub]
		return nil, s.SetStatus(ctx, n[0], n[1], status)
	case "watches check":
		n, err := ids(a[2:], 1)
		if err != nil {
			return nil, err
		}
		found, err := s.CheckNow(ctx, n[0])
		return map[string]int{"found": found}, err
	case "watches autobook":
		// watches autobook ID VERSION on --consent | off
		if len(a) < 5 {
			return nil, cliError("usage: watches autobook ID VERSION on --consent | off")
		}
		n, err := ids(a[2:4], 2)
		if err != nil {
			return nil, err
		}
		on, err := onOff(a[4])
		if err != nil {
			return nil, err
		}
		if (on && (len(a) != 6 || a[5] != "--consent")) || !on && len(a) != 5 {
			return nil, cliError("enabling automatic booking requires --consent")
		}
		return nil, s.SetAutoBook(ctx, n[0], n[1], on)
	case "account status":
		return s.AccountStatus(ctx)
	case "account mode":
		return s.LoginMode(ctx)
	case "account login":
		var c struct{ Login, Password string }
		if err := decodeBody(body, &c); err != nil {
			return nil, err
		}
		if c.Login == "" || c.Password == "" {
			return nil, cliError("login and password are required on stdin")
		}
		return nil, s.SignInAttempt(ctx, portal.Credentials{Login: c.Login, Password: c.Password}, rand.Text())
	case "account verify":
		return nil, s.CheckAccess(ctx)
	case "account logout":
		if len(a) != 2 {
			return nil, cliError("usage: account logout")
		}
		return nil, s.Disconnect(ctx)
	case "channels list":
		return listResult(s.Destinations(ctx))
	case "channels set":
		// channels set DESTINATION KIND on|off
		if len(a) != 5 {
			return nil, cliError("usage: channels set DESTINATION KIND on|off")
		}
		n, err := ids(a[2:3], 1)
		if err != nil {
			return nil, err
		}
		on, err := onOff(a[4])
		if err != nil {
			return nil, err
		}
		return nil, s.SetSubscription(ctx, n[0], a[3], on)
	case "directory cities":
		return listResult(s.Cities(ctx))
	case "directory services":
		return listResult(s.Services(ctx))
	case "directory providers":
		n, err := ids(a[2:], 2)
		if err != nil {
			return nil, err
		}
		return s.Providers(ctx, int(n[0]), int(n[1]))
	case "directory search":
		if len(a) < 4 {
			return nil, cliError("usage: directory search CITY QUERY")
		}
		n, err := ids(a[2:3], 1)
		if err != nil {
			return nil, err
		}
		return s.SearchProcedures(ctx, int(n[0]), strings.Join(a[3:], " "), 20, 0)
	}
	switch a[0] {
	case "slots":
		// slots [LIMIT [OFFSET]]
		page := []int64{20, 0}
		if len(a) > 3 {
			return nil, cliError("usage: slots [LIMIT [OFFSET]]")
		}
		for i, v := range a[1:] {
			n, err := strconv.ParseInt(v, 10, 32)
			if err != nil || n < 0 {
				return nil, cliError("invalid number")
			}
			page[i] = n
		}
		return s.AvailableSlots(ctx, int(page[0]), int(page[1]))
	case "place":
		n, err := ids(a[1:], 1)
		if err != nil {
			return nil, err
		}
		return s.Place(ctx, n[0])
	case "book":
		if len(a) != 3 || a[2] != "--confirm" {
			return nil, cliError("usage: book SLOT --confirm")
		}
		n, err := ids(a[1:2], 1)
		if err != nil {
			return nil, err
		}
		b, existing, err := s.BookSlotResult(ctx, n[0])
		if errors.Is(err, portal.ErrBookingUnknown) || err == nil && b.Status != "confirmed" {
			return nil, cliError("booking not confirmed, check the patient portal before booking again")
		}
		return map[string]any{"booking": b, "already_recorded": existing}, err
	case "bookings":
		return listResult(s.Bookings(ctx))
	case "reminders":
		if len(a) != 3 {
			return nil, cliError("usage: reminders BOOKING on|off")
		}
		n, err := ids(a[1:2], 1)
		if err != nil {
			return nil, err
		}
		on, err := onOff(a[2])
		if err != nil {
			return nil, err
		}
		return s.UpdateReminders(ctx, n[0], on)
	}
	return nil, cliError("unknown command; run: luxmed-watcher ctl --help")
}

func ids(a []string, want int) ([]int64, error) {
	if len(a) != want {
		return nil, cliError(fmt.Sprintf("expected %d numeric arguments", want))
	}
	out := make([]int64, want)
	for i, v := range a {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return nil, cliError("invalid number")
		}
		out[i] = n
	}
	return out, nil
}

func onOff(v string) (bool, error) {
	switch v {
	case "on":
		return true, nil
	case "off":
		return false, nil
	}
	return false, cliError("expected on or off")
}

func decodeBody(body json.RawMessage, v any) error {
	d := json.NewDecoder(strings.NewReader(string(body)))
	d.DisallowUnknownFields()
	if len(body) == 0 || d.Decode(v) != nil {
		return cliError("invalid JSON on stdin")
	}
	return nil
}

func operatorError(err error) error {
	if err == nil {
		return nil
	}
	var e cliError
	if errors.As(err, &e) {
		return e
	}
	if errors.Unwrap(err) != nil {
		return cliError("could not save interface state, check database availability")
	}
	return cliError(err.Error())
}

// publicError never forwards upstream text: only known sentinels pass.
var cliPublicErrors = []error{
	watches.ErrForbidden, watches.ErrInvalid, watches.ErrNotFound, watches.ErrStale,
	watches.ErrVersionRequired, watches.ErrDoctorRulesRequired, watches.ErrRateLimited, watches.ErrInactive, watches.ErrNoProbe,
	portal.ErrNoAccount, portal.ErrAuthentication, portal.ErrUnavailable, portal.ErrBrowserBusy,
	portal.ErrPartialResults, portal.ErrUnsupported, portal.ErrSlotTaken, portal.ErrBookingInPortal, portal.ErrBookingNotSent,
	portal.ErrBookingUnknown, delivery.ErrInvalidKind, delivery.ErrInvalidDestination,
	core.ErrSlotNotFound, context.Canceled, context.DeadlineExceeded,
}

func publicError(err error) string {
	var e cliError
	if errors.As(err, &e) {
		return e.Error()
	}
	for _, known := range cliPublicErrors {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return "operation failed, check account access and service status"
}

const cliUsage = `Usage: luxmed-watcher ctl COMMAND

Talks to the running Watcher over its private local socket.

Operator:
  status                               adapter status
  web|mini|telegram on|off             enable or disable an interface
  login                                print a one-time enroll/login code

Local owner (identity watcher:local/owner):
  watches list | show ID | check ID
  watches create                       watch JSON on stdin
  watches edit ID VERSION              filter JSON on stdin; disables autobook
  watches pause|resume|delete ID VERSION
  watches autobook ID VERSION on --consent | off
  slots [LIMIT [OFFSET]]
  place SLOT_ID                        clinic address and map links
  book SLOT_ID --confirm               submits a real booking
  bookings
  reminders BOOKING on|off
  channels available | connect NAME | disconnect ID
  channels list | set DESTINATION KIND on|off
  directory cities | services | providers CITY SERVICE | search CITY QUERY
  account status | mode | verify | logout
  account login                        login and password lines on stdin
`

// RunCLI is the client side of "luxmed-watcher ctl". It needs no config and
// reads secrets only from stdin.
func RunCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(stdout, cliUsage)
		return 0
	}
	req := cliRequest{Args: args}
	body, err := cliBody(args, stdin, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	req.Body = body
	name, err := security.CLISocket()
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	resp, err := cliCall(name, req)
	if err != nil {
		if args[0] == "book" {
			fmt.Fprintln(stderr, "booking result unknown, check the patient portal before booking again")
		} else {
			fmt.Fprintln(stderr, "error: cannot obtain a result from Watcher:", err)
		}
		return 1
	}
	if !resp.OK {
		fmt.Fprintln(stderr, "error:", resp.Error)
		return 1
	}
	if resp.Data != nil {
		out := json.NewEncoder(stdout)
		out.SetIndent("", "  ")
		if err := out.Encode(resp.Data); err != nil {
			fmt.Fprintln(stderr, "error writing result:", err)
			return 1
		}
	} else {
		fmt.Fprintln(stdout, "OK")
	}
	return 0
}

func cliBody(args []string, stdin io.Reader, prompt io.Writer) (json.RawMessage, error) {
	key := args[0]
	if len(args) > 1 {
		key += " " + args[1]
	}
	in := io.LimitReader(stdin, cliMaxRequest/2)
	switch key {
	case "watches create", "watches edit":
		raw, err := io.ReadAll(in)
		if err != nil || !json.Valid(raw) {
			return nil, errors.New("expected JSON on stdin")
		}
		return raw, nil
	case "account login":
		if len(args) != 2 {
			return nil, errors.New("use stdin for credentials")
		}
		if file, ok := stdin.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
			read := func(label string) (string, error) {
				fmt.Fprint(prompt, label)
				value, err := term.ReadPassword(int(file.Fd()))
				fmt.Fprintln(prompt)
				return string(value), err
			}
			login, err := read("Login (hidden): ")
			if err != nil {
				return nil, err
			}
			password, err := read("Password: ")
			if err != nil {
				return nil, err
			}
			return json.Marshal(portal.Credentials{Login: login, Password: password})
		}
		lines := bufio.NewScanner(in)
		var c struct{ Login, Password string }
		if lines.Scan() {
			c.Login = strings.TrimSpace(lines.Text())
		}
		if lines.Scan() {
			c.Password = strings.TrimRight(lines.Text(), "\r")
		}
		if c.Login == "" || c.Password == "" {
			return nil, errors.New("expected login and password lines on stdin")
		}
		return json.Marshal(c)
	}
	return nil, nil
}

func cliCall(name string, req cliRequest) (cliResponse, error) {
	var resp cliResponse
	conn, err := net.DialTimeout("unix", name, 5*time.Second)
	if err != nil {
		return resp, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(cliDeadline + 10*time.Second))
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return resp, err
	}
	d := json.NewDecoder(conn)
	d.UseNumber()
	err = d.Decode(&resp)
	return resp, err
}
