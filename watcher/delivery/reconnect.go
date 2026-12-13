package delivery

import "time"

// ReconnectDeliveryRejected marks a retryable attempt known to have failed.
type ReconnectDeliveryRejected struct {
	RetryAfter time.Duration
	BeforeSend bool
	// A nonzero limit counts explicit blocked responses in this episode.
	ForbiddenLimit int
}

func (err *ReconnectDeliveryRejected) Error() string {
	if err.BeforeSend {
		return "reconnect warning could not be sent"
	}
	return "channel temporarily rejected reconnect warning"
}
