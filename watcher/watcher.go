// Package watcher is the in-process API for trusted hosts. Authenticate the
// external identity before requesting a Session. Import adapters separately.
package watcher

import (
	"context"

	"github.com/maksimsurmach/luxmed-watcher/internal/core"
)

type (
	ProcedurePicks = core.ProcedurePicks
	ProcedurePage  = core.ProcedurePage
	Engine         = core.Engine
	Session        = core.Session
	Config         = core.Config
	Backend        = core.Backend
	Preferences    = core.Preferences
	AccountStatus  = core.AccountStatus
	ViewerIssuer   = core.ViewerIssuer
	SessionCheck   = core.SessionCheck
	LoginMode      = core.LoginMode
	Slot           = core.Slot
	SlotPage       = core.SlotPage
	SlotQuery      = core.SlotQuery
	SlotList       = core.SlotList
)

var (
	ErrSlotNotFound = core.ErrSlotNotFound
	ErrAlreadyRun   = core.ErrAlreadyRun
)

// Open acquires the sole engine lease. The caller owns the database and must
// close the engine before closing the database. Configure Factory for password
// sign-in and Workers for profile-based sign-in.
func Open(parent context.Context, db Backend, cfg Config) (*Engine, error) {
	return core.Open(parent, db, cfg)
}
