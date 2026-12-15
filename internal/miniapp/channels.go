package miniapp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/webauth"
	"github.com/maksimsurmach/luxmed-watcher/watcher"
	"github.com/maksimsurmach/luxmed-watcher/watcher/delivery"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

// Notifications exposes only operator-verified channels and the public push key.
type Notifications struct {
	PublicKey  string
	Available  func(webauth.Identity) []string
	Connect    func(context.Context, int64, webauth.Identity, string, json.RawMessage) (int64, error)
	Disconnect func(context.Context, int64, int64) error
}

type channelView struct {
	ID       int64           `json:"id"`
	Channel  string          `json:"channel"`
	Instance string          `json:"instance"`
	Enabled  map[string]bool `json:"enabled"`
}

func (d *dashboard) channelRoutes(mux *http.ServeMux) {
	for _, name := range []string{"channels", "link-telegram", "unlink-telegram", "subscription", "connect-notification", "disconnect-notification"} {
		mux.HandleFunc("POST "+dashboardPrefix+name, d.authorizeWeb(func(w http.ResponseWriter, r *http.Request, u domain.User) {
			identity, ok := r.Context().Value(webIdentityKey{}).(webauth.Identity)
			if !ok || d.cfg.IsPrimary == nil {
				reply(w, http.StatusForbidden, nil)
				return
			}
			ctx := r.Context()
			session, err := d.cfg.Engine.Session(ctx, identity.Issuer, identity.Subject)
			if err != nil {
				dashboardResult(w, nil, err)
				return
			}
			primary, err := d.cfg.IsPrimary(ctx, u.ID, identity.Issuer, identity.Subject)
			if err != nil {
				dashboardResult(w, nil, err)
				return
			}
			d.channelAction(w, r, name, session, primary, u.ID, identity)
		}))
	}
}

func (d *dashboard) channelAction(w http.ResponseWriter, r *http.Request, name string, s *watcher.Session, primary bool, userID int64, identity webauth.Identity) {
	ctx := r.Context()
	var input struct {
		Channel      string
		Subscription json.RawMessage
		TelegramID   string
		ID           int64
		Kind         string
		Enabled      *bool
	}
	if !decodeDashboard(w, r, &input) {
		return
	}
	var err error
	notifications := d.cfg.Notifications
	telegramEnabled := d.cfg.BotID > 0 && (d.cfg.TelegramEnabled == nil || d.cfg.TelegramEnabled())
	switch name {
	case "connect-notification":
		if notifications.Connect == nil {
			dashboardResult(w, nil, watches.ErrForbidden)
			return
		}
		id, e := notifications.Connect(ctx, userID, identity, input.Channel, input.Subscription)
		if errors.Is(e, delivery.ErrInvalidDestination) {
			e = watches.ErrInvalid
		}
		dashboardResult(w, map[string]int64{"id": id}, e)
		return
	case "disconnect-notification":
		if notifications.Disconnect == nil || input.ID <= 0 {
			err = watches.ErrInvalid
		} else {
			err = notifications.Disconnect(ctx, userID, input.ID)
		}
	case "channels":
		id, e := s.LinkedTelegram(ctx)
		if e != nil {
			dashboardResult(w, nil, e)
			return
		}
		var telegram string
		if id != 0 {
			telegram = strconv.FormatInt(id, 10)
		}
		rows, e := s.Destinations(ctx)
		if e != nil {
			dashboardResult(w, nil, e)
			return
		}
		views := make([]channelView, 0, len(rows))
		for _, row := range rows {
			views = append(views, channelView{row.ID, row.Channel, row.Instance, row.Enabled})
		}
		var available []string
		if notifications.Available != nil {
			available = notifications.Available(identity)
		}
		reply(w, http.StatusOK, map[string]any{"available": available, "pushKey": notifications.PublicKey, "canLink": primary, "telegramEnabled": telegramEnabled, "telegramID": telegram, "destinations": views})
		return
	case "link-telegram", "unlink-telegram":
		id, valid := canonicalPositive(input.TelegramID, maxTelegramID)
		if !primary || !valid {
			reply(w, http.StatusForbidden, nil)
			return
		}
		if name == "link-telegram" {
			if !telegramEnabled || d.cfg.AdminTelegramIDs[id] {
				reply(w, http.StatusForbidden, nil)
				return
			}
			proof, e := s.BeginLink(ctx, "telegram", input.TelegramID)
			dashboardResult(w, map[string]string{"proof": proof}, e)
			return
		}
		err = s.Unlink(ctx, "telegram", input.TelegramID)
	case "subscription":
		if input.ID <= 0 || input.Enabled == nil {
			err = watches.ErrInvalid
		} else {
			err = s.SetSubscription(ctx, input.ID, input.Kind, *input.Enabled)
			if errors.Is(err, delivery.ErrInvalidKind) {
				err = watches.ErrInvalid
			}
		}
	}
	dashboardResult(w, map[string]bool{"ok": true}, err)
}
