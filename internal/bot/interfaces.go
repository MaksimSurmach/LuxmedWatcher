package bot

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

func (b *Bot) enabled(name string) bool {
	if b.cfg.Modes == nil {
		return true
	}
	life, _ := b.cfg.Modes.Watch(name)
	return life != nil && life.Err() == nil
}

func (b *Bot) hasMiniApp() bool {
	return b.cfg.MiniApp != nil && b.enabled("mini")
}

// The transport already verified a private chat. A linked secondary identity
// must not inherit the primary account's installation privileges.
func (b *Bot) manageInterfaces(ctx context.Context, user model.User, args string) {
	id := user.TelegramUserID
	if !user.IsAdmin() || !b.cfg.AdminTelegramIDs[id] || b.cfg.IsPrimary == nil || b.cfg.Modes == nil {
		b.showMenu(user)
		return
	}
	primary, err := b.cfg.IsPrimary(ctx, user.ID, "telegram", strconv.FormatInt(id, 10))
	if err != nil || !primary {
		b.send(user, b.catalog.T(user.Locale, "errors.generic"), nil)
		return
	}
	fields := strings.Fields(args)
	if len(fields) == 3 && (fields[0] == "web" || fields[0] == "mini") && (fields[1] == "on" || fields[1] == "off") && fields[2] == "confirm" {
		if err := b.cfg.Modes.Set(fields[0], fields[1] == "on"); err != nil {
			b.send(user, b.catalog.T(user.Locale, "interfaces.failed"), nil)
			return
		}
		b.logger.Info("interface setting changed", "source", "telegram", "interface", fields[0], "enabled", fields[1] == "on")
	}
	modes := b.cfg.Modes.Status()
	b.send(user, fmt.Sprintf("Web · %s\nMini App · %s\n\n%s", modes["web"], modes["mini"], b.catalog.T(user.Locale, "interfaces.help")), nil)
}
