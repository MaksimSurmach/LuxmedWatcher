// Package delivery separates a durable delivery attempt from a channel's renderer and network client.
package delivery

import (
	"context"
	"sync"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

const (
	SlotsFound        = "slots_found"
	ReconnectRequired = "reconnect_required"
)

type Route struct {
	Channel, Instance string
}

type Destination struct {
	Route
	ID, UserID      int64
	Address, Locale string
}

// Message contains only the currently available subset of a batch. A retry or
// a late subscriber must never receive a stale slot or a portal credential.
type Message struct {
	EventID int64
	Kind    string
	Watch   model.Watch
	Slots   []model.AppointmentHistory
	Booking model.Booking
}

type Outcome string

const (
	Accepted     Outcome = "accepted"
	ProvenUnsent Outcome = "proven_unsent"
	Rejected     Outcome = "rejected"
	Unknown      Outcome = "unknown"
)

// Only ProvenUnsent permits an automatic retry. An empty Result is unknown.
type Result struct {
	Outcome    Outcome
	Receipt    string
	RetryAfter time.Duration
}

// RatingPreview is an optional sender capability for slot notifications.
// Return the number of visible doctors' slots to enrich, or zero to skip.
// Ordinary senders receive the original message without a provider lookup.
type RatingPreview interface {
	Sender
	RatingPreviewLimit(totalSlots int) int
}

type Sender interface {
	Deliver(context.Context, Destination, Message) Result
}

// Claim is a lease, not authority to send. BeginDelivery revalidates the
// recipient and content and commits the sending marker before returning.
type Claim struct {
	EventID, DestinationID int64
	Token                  string
	Route                  Route
}

type Queue interface {
	ClaimDelivery(context.Context, Route, time.Time) (Claim, bool, error)
	BeginDelivery(context.Context, Claim, time.Time) (Destination, Message, bool, error)
	FinishDelivery(context.Context, Claim, Result, time.Time) error
}

type worker struct {
	sender Sender
	wake   chan struct{}
}

// Dispatcher runs independent consumers, so a blocked channel cannot delay another.
type Dispatcher struct {
	queue   Queue
	workers map[Route]worker
}

func New(queue Queue, senders map[Route]Sender) *Dispatcher {
	d := &Dispatcher{queue: queue, workers: make(map[Route]worker)}
	for route, sender := range senders {
		d.workers[route] = worker{sender: sender, wake: make(chan struct{}, 1)}
	}
	return d
}

// Wake is a best-effort latency optimization. Polling also recovers committed
// work after a lost wakeup or a restart.
func (d *Dispatcher) Wake() {
	for _, w := range d.workers {
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
}

func (d *Dispatcher) Run(ctx context.Context, report func(error)) {
	var wg sync.WaitGroup
	for route, w := range d.workers {
		wg.Go(func() {
			tick := time.NewTicker(2 * time.Second)
			defer tick.Stop()
			for ctx.Err() == nil {
				for range 32 {
					ok, err := d.next(ctx, route, w.sender)
					if err != nil && ctx.Err() == nil {
						report(err)
					}
					if err != nil || !ok || ctx.Err() != nil {
						break
					}
				}
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				case <-w.wake:
				}
			}
		})
	}
	wg.Wait()
}

func (d *Dispatcher) next(ctx context.Context, route Route, sender Sender) (bool, error) {
	claim, ok, err := d.queue.ClaimDelivery(ctx, route, time.Now())
	if !ok || err != nil {
		return false, err
	}
	to, msg, send, err := d.queue.BeginDelivery(ctx, claim, time.Now())
	if !send || err != nil {
		return true, err
	}
	sendCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result := sender.Deliver(sendCtx, to, msg)
	record, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	return true, d.queue.FinishDelivery(record, claim, result, time.Now())
}
